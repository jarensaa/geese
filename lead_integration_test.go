//go:build integration

package geese

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// What a leader does when something goes wrong around it: a leader before it
// died, its own lock went, or the weather turned.

// storm is weather that never calms, as while a rollout can't settle.
type storm struct{}

func (storm) Calm(context.Context) (bool, error) { return false, nil }

func joinServing(t *testing.T, ctx context.Context, url string, latest int64, weather Weather, migrator Migrator, capabilities ...Capability) *Flock {
	t.Helper()
	live, err := Join(ctx, Config{DatabaseURL: url, Name: "goose", Release: "dev", Weather: weather, Migrator: migrator,
		Window: Window{ServeFrom: 1, Latest: latest}, Capabilities: capabilities})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(live.Land)
	return live
}

func execute(t *testing.T, ctx context.Context, conn *sql.DB, statement string) {
	t.Helper()
	if _, err := conn.ExecContext(ctx, statement); err != nil {
		t.Fatal(err)
	}
}

func headingOf(t *testing.T, ctx context.Context, conn *sql.DB) (heading sql.NullInt64) {
	t.Helper()
	if err := conn.QueryRowContext(ctx, `SELECT heading_for FROM geese_flight`).Scan(&heading); err != nil {
		t.Fatal(err)
	}
	return heading
}

// A heading a dead leader left is seen through in any weather, as a rollback
// can't settle while it's set; without one, a leader waits for calm.
func TestAHeadingLeftBehindIsSeenThroughInAStorm(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, c := range []struct {
		name  string
		moved bool // the migration was applied before its leader died
	}{{"not migrated", false}, {"migrated", true}} {
		t.Run(c.name, func(t *testing.T) {
			conn, url := standIn(t, ctx)
			live := joinServing(t, ctx, url, 2, storm{}, ledger{})
			if err := live.TryMigrate(ctx); err != nil || ledgerVersion(t, ctx, conn) != 1 {
				t.Fatalf("migrated in a storm: %v", err)
			}
			execute(t, ctx, conn, `UPDATE geese_flight SET heading_for=2`)
			if c.moved {
				execute(t, ctx, conn, `UPDATE ledger SET version=2`)
			}
			if err := live.Honk(ctx); err != nil {
				t.Fatal(err)
			}
			if err := live.TryMigrate(ctx); err != nil {
				t.Fatal(err)
			}
			if heading := headingOf(t, ctx, conn); heading.Valid || ledgerVersion(t, ctx, conn) != 2 {
				t.Fatalf("heading %v at schema %d", heading, ledgerVersion(t, ctx, conn))
			}
			// It ran live, so the image before it may come back.
			joinServing(t, ctx, url, 1, storm{}, ledger{})
		})
	}
}

// A flock left down for a migration with downtime comes back in a storm too.
func TestDowntimeLeftBehindEndsInAStorm(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, url := standIn(t, ctx)
	live := joinServing(t, ctx, url, 2, storm{}, classified{change: Change{Downtime: true}})
	execute(t, ctx, conn, `UPDATE geese_flight SET heading_for=2,roosting=true`)
	flying, stop := context.WithCancel(ctx)
	defer stop()
	go live.Fly(flying)
	for range 100 {
		time.Sleep(100 * time.Millisecond)
		if _, release, err := live.Admit(ctx); err == nil {
			release()
			if live.Version() == 2 {
				return
			}
		}
	}
	t.Fatalf("still down: heading %v at schema %d", headingOf(t, ctx, conn), ledgerVersion(t, ctx, conn))
}

// A heading the schema is already past, as an offline migration leaves it,
// doesn't hold up the flock.
func TestAStaleHeadingIsCleared(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, url := standIn(t, ctx)
	joinServing(t, ctx, url, 3, ClearSkies{}, ledger{}).Land()
	execute(t, ctx, conn, `UPDATE geese_flight SET heading_for=2; UPDATE ledger SET version=3`)
	live := joinServing(t, ctx, url, 4, ClearSkies{}, ledger{}, Capability{Name: "comments", MinimumSchema: 3})
	for range 2 {
		if err := live.TryMigrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if heading := headingOf(t, ctx, conn); heading.Valid || ledgerVersion(t, ctx, conn) != 4 {
		t.Fatalf("heading %v at schema %d", heading, ledgerVersion(t, ctx, conn))
	}
	if err := live.TryActivate(ctx); err != nil {
		t.Fatal(err)
	}
	if on, err := live.Active(ctx, "comments"); err != nil || !on {
		t.Fatalf("not activated: %v", err)
	}
	// How the schema got to 2 and 3 isn't known, so nothing says they ran live.
	var legs int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM geese_journey WHERE version<4`).Scan(&legs); err != nil || legs != 0 {
		t.Fatalf("%d legs the flock didn't fly: %v", legs, err)
	}
}

// held is a migration that waits to be let go on, then fails if it's to.
type held struct {
	ledger
	started, proceed chan struct{}
	err              error
}

func (m held) MigrateTo(ctx context.Context, conn *sql.DB, target int64) error {
	m.started <- struct{}{}
	<-m.proceed
	if m.err != nil {
		return m.err
	}
	return m.ledger.MigrateTo(ctx, conn, target)
}

// A leader whose lock went with its connection, and whose attempt then fails,
// leaves the heading to the leader that took over.
func TestALeaderThatLostTheLeadLeavesTheHeading(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, url := standIn(t, ctx)
	failed := errors.New("failed")
	first := held{started: make(chan struct{}, 1), proceed: make(chan struct{}), err: failed}
	second := held{started: make(chan struct{}, 1), proceed: make(chan struct{})}
	a, b := joinServing(t, ctx, url, 2, ClearSkies{}, first), joinServing(t, ctx, url, 2, ClearSkies{}, second)
	migratedA, migratedB := make(chan error, 1), make(chan error, 1)
	go func() { migratedA <- a.TryMigrate(ctx) }()
	<-first.started
	execute(t, ctx, conn, `SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype='advisory' AND granted
		AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`)
	// The backend lets go of the lock as it ends, a moment later.
	go func() {
		for {
			if err := b.TryMigrate(ctx); err != nil || b.Version() == 2 || ctx.Err() != nil {
				migratedB <- err
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	<-second.started
	close(first.proceed)
	if err := <-migratedA; !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if heading := headingOf(t, ctx, conn); heading.Int64 != 2 {
		t.Fatalf("the heading was cleared while another leader migrates: %v", heading)
	}
	close(second.proceed)
	if err := <-migratedB; err != nil {
		t.Fatal(err)
	}
	joinServing(t, ctx, url, 1, ClearSkies{}, ledger{})
}

// A capability's prerequisite may take as long as it takes: the flock honks on.
func TestASlowPrerequisiteHoldsUpNoHonk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, url := standIn(t, ctx)
	checking, checked := make(chan struct{}), make(chan struct{})
	capability := Capability{Name: "search", MinimumSchema: 1, Ready: func(context.Context, *sql.Tx) (bool, error) {
		close(checking)
		<-checked
		return true, nil
	}}
	leader := joinServing(t, ctx, url, 1, ClearSkies{}, ledger{}, capability)
	activated := make(chan error, 1)
	go func() { activated <- leader.TryActivate(ctx) }()
	<-checking
	honkCtx, done := context.WithTimeout(ctx, 3*time.Second)
	err := leader.Honk(honkCtx)
	done()
	close(checked)
	if err != nil {
		t.Fatalf("a honk waited for the prerequisite: %v", err)
	}
	if err := <-activated; err != nil {
		t.Fatal(err)
	}
	if on, err := leader.Active(ctx, "search"); err != nil || !on {
		t.Fatalf("not activated: %v", err)
	}
}

// A goose that joined while the prerequisite was checked, and doesn't serve
// the capability, holds it back.
func TestACapabilityIsCheckedAgainAfterItsPrerequisite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, url := standIn(t, ctx)
	leader := joinServing(t, ctx, url, 1, ClearSkies{}, ledger{}, Capability{Name: "search", MinimumSchema: 1, Ready: func(context.Context, *sql.Tx) (bool, error) {
		joinServing(t, ctx, url, 1, ClearSkies{}, ledger{})
		return true, nil
	}})
	if err := leader.TryActivate(ctx); err != nil {
		t.Fatal(err)
	}
	if on, err := leader.Active(ctx, "search"); err != nil || on {
		t.Fatalf("activated with a goose heard that doesn't serve it: %v", err)
	}
}

// A rolled-back image reads the flock's journey with the capabilities: a
// read its request abandons there is the request's failure, not the goose's.
func TestAbandonedCapabilityReadOnARolledBackImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, url := standIn(t, ctx)
	if err := joinServing(t, ctx, url, 2, ClearSkies{}, ledger{}).TryMigrate(ctx); err != nil {
		t.Fatal(err)
	}
	old := joinServing(t, ctx, url, 1, ClearSkies{}, ledger{})
	work, release, err := old.Admit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE geese_journey`); err != nil {
		t.Fatal(err)
	}
	reading, abandon := context.WithTimeout(ctx, 300*time.Millisecond)
	defer abandon()
	if _, err := old.Capabilities(reading); err == nil {
		t.Fatal("read past the lock")
	}
	if !old.Ready() || work.Err() != nil {
		t.Fatal("an abandoned read grounded its goose")
	}
}
