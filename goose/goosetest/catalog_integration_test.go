//go:build integration

package goosetest

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jarensaa/geese/geesetest"
)

// What a column holds is more than its type's name.
func TestTheCatalogNoticesHowAColumnIsDefined(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	first, _ := geesetest.Start(t, ctx)
	second, _ := geesetest.Start(t, ctx)
	for _, c := range []struct {
		name, first, second string
		same                bool
	}{
		{"the same", "x varchar(10) NOT NULL DEFAULT 'a'", "x varchar(10) NOT NULL DEFAULT 'a'", true},
		{"length", "x varchar(10)", "x varchar(200)", false},
		{"precision", "x numeric(10,2)", "x numeric(4,0)", false},
		{"generated", "x int, y int GENERATED ALWAYS AS (x+1) STORED", "x int, y int", false},
		{"collation", `x text COLLATE "C"`, "x text", false},
		{"default", "x int DEFAULT 1", "x int DEFAULT 2", false},
		{"nullable", "x int NOT NULL", "x int", false},
	} {
		if _, err := first.ExecContext(ctx, `DROP TABLE IF EXISTS a; CREATE TABLE a (`+c.first+`)`); err != nil {
			t.Fatal(err)
		}
		if _, err := second.ExecContext(ctx, `DROP TABLE IF EXISTS a; CREATE TABLE a (`+c.second+`)`); err != nil {
			t.Fatal(err)
		}
		if same := reflect.DeepEqual(catalog(t, ctx, first, nil), catalog(t, ctx, second, nil)); same != c.same {
			t.Errorf("%s: the same schema: %v, want %v", c.name, same, c.same)
		}
	}
}
