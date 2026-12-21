package check

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jarensaa/geese"
)

var layout = Layout{Migrations: "server/db/migrations", Code: "server/db/migrationcode", Source: "server", Tokens: "support"}

var plan = geese.FlightPlan{MaxActiveVersions: 4, MinimumSupportedVersion: 1, LatestMigrationVersion: 4, MinimumServeVersion: 4}

func migrations(versions ...int) []string {
	paths := []string{}
	for _, version := range versions {
		paths = append(paths, fmt.Sprintf("server/db/migrations/%05d_change.sql", version))
	}
	return paths
}

func with(change func(*geese.FlightPlan)) geese.FlightPlan {
	p := plan
	change(&p)
	return p
}

func expect(t *testing.T, problems []string, want string) {
	t.Helper()
	if want == "" && len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if want != "" && !strings.Contains(strings.Join(problems, "\n"), want) {
		t.Fatalf("problems %v don't say %q", problems, want)
	}
}

func TestTheMigrationWindow(t *testing.T) {
	expect(t, Migrations(migrations(1, 2, 3, 4), plan, layout), "")
	expect(t, Migrations(migrations(1, 2, 3, 4, 5), with(func(p *geese.FlightPlan) {
		p.LatestMigrationVersion, p.MinimumServeVersion = 5, 5
	}), layout), "exceed the 4-version cap")
	baseline := []string{"server/db/migrations/00004_baseline.sql", "server/db/migrations/00005_change.sql"}
	expect(t, Migrations(baseline, with(func(p *geese.FlightPlan) {
		p.MinimumSupportedVersion, p.LatestMigrationVersion, p.MinimumServeVersion = 4, 5, 5
	}), layout), "")
	expect(t, Migrations(migrations(4, 5), with(func(p *geese.FlightPlan) {
		p.MinimumSupportedVersion, p.LatestMigrationVersion, p.MinimumServeVersion = 4, 5, 5
	}), layout), "complete SQL baseline")
	expect(t, Migrations(append(migrations(1, 2, 3, 4), "server/db/migrationcode/00005_backfill.go"), plan, layout), "no executor")
	duplicate := append(migrations(1, 3), "server/db/migrations/00003_other.sql")
	problems := Migrations(duplicate, with(func(p *geese.FlightPlan) {
		p.LatestMigrationVersion, p.MinimumServeVersion = 3, 3
	}), layout)
	expect(t, problems, "both")
	expect(t, problems, "consecutive")
	expect(t, Migrations(migrations(1, 2, 3), plan, layout), "latestMigrationVersion 4")
	expect(t, Migrations([]string{"server/db/migrations/notes.txt"}, plan, layout), "numbered SQL migration")
	// Other directories are none of its business.
	expect(t, Migrations(append(migrations(1, 2, 3, 4), "server/db/queries/lists.sql"), plan, layout), "")
}

func TestDisruptive(t *testing.T) {
	declares := with(func(p *geese.FlightPlan) { p.Unused = []string{"lists.archived"} })
	got := Disruptive(map[string]string{
		// The baseline is applied to an empty database, outside the flock.
		"server/db/migrations/00001_baseline.sql": "-- +goose Up\nUPDATE lists SET name = 'x';",
		"server/db/migrations/00002_colour.sql":   "-- +goose Up\nALTER TABLE lists ADD COLUMN colour text;",
		"server/db/migrations/00003_archive.sql":  "-- +goose Up\nALTER TABLE lists DROP COLUMN archived;",
		"server/db/migrations/00004_invites.sql":  "-- +goose Up\nDROP TABLE invites;",
		"server/db/migrations/00005_rename.sql":   "-- +goose Up\nALTER TABLE lists RENAME name TO title;",
	}, declares)
	want := []string{
		"server/db/migrations/00004_invites.sql drops invites, which the flight plan doesn't declare unused",
		`server/db/migrations/00005_rename.sql would disrupt the flock: geese can't tell code already serving keeps working through "ALTER TABLE lists RENAME name TO title": make it in steps that do`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDowntimeIsAllowedAndSaid(t *testing.T) {
	migrations := map[string]string{
		"server/db/migrations/00002_rename.sql": "-- +geese downtime\n-- +goose Up\nALTER TABLE lists RENAME name TO title;",
		"server/db/migrations/00003_colour.sql": "-- +goose Up\nALTER TABLE lists ADD COLUMN colour text;",
	}
	expect(t, Disruptive(migrations, plan), "")
	if got := Downtime(migrations, plan); !slices.Equal(got, []string{"server/db/migrations/00002_rename.sql takes the flock down while it runs, and the releases before it can't be rolled back to"}) {
		t.Errorf("%q", got)
	}
}

func TestCompatibilityFilesNameTheirToken(t *testing.T) {
	window := with(func(p *geese.FlightPlan) { p.MinimumServeVersion = 3 })
	expect(t, Compatibility(map[string]string{"server/app/compat_v0003_lists.go": "const _ = support.ServeV3"}, window, layout), "")
	expect(t, Compatibility(map[string]string{"server/app/compat_v0003.go": "package app"}, window, layout), "missing the compile-time support.ServeV3")
	expect(t, Compatibility(map[string]string{"server/app/compat_v0002.go": "const _ = support.ServeV2"}, window, layout), "outside the serving window")
}

// A longer version's token isn't a shorter one's.
func TestCompatibilityTokensAreWhole(t *testing.T) {
	window := geese.FlightPlan{MinimumServeVersion: 1, LatestMigrationVersion: 4}
	expect(t, Compatibility(map[string]string{"compat_v0001.go": "const _ = support.ServeV12"}, window, Layout{Tokens: "support"}), "ServeV1 guard")
}

func TestTokens(t *testing.T) {
	got := Tokens(with(func(p *geese.FlightPlan) { p.MinimumSupportedVersion, p.MinimumServeVersion = 3, 3 }), "support", "server/db/flightplan.json")
	want := "// Code generated by geese tokens from server/db/flightplan.json; DO NOT EDIT.\npackage support\n\nconst ServeV3 = true\nconst ServeV4 = true\nconst MigrateV3 = true\nconst MigrateV4 = true\n"
	if got != want {
		t.Fatalf("tokens:\n%s\nwant:\n%s", got, want)
	}
}
