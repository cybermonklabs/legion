package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestRunsToTheEndOnAMigratedEmptyDatabase(t *testing.T) {
	address := storetest.Empty(t)
	ctx := context.Background()
	database, err := store.Open(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx); err != nil {
		database.Pool.Close()
		t.Fatal(err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		database.Pool.Close()
		t.Fatal(err)
	}
	database.Pool.Close()
	t.Setenv("DISPATCH_COPY_DATABASE_URL", address)
	for _, rls := range []bool{false, true} {
		var out bytes.Buffer
		ended := run(config{runs: 2, limit: 20, rls: rls, statementTimeout: time.Minute, lockTimeout: 5 * time.Second,
			idleTimeout: time.Minute, runTimeout: 10 * time.Minute}, &out)
		t.Logf("rls=%v ended %d:\n%s", rls, ended, out.String())
		if ended != 0 {
			t.Fatalf("rls=%v: the run ended %d", rls, ended)
		}
		steps, runs := 0, 0
		for line := range strings.Lines(out.String()) {
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatalf("a line is not JSON: %v", err)
			}
			if fields["error"] != nil {
				t.Errorf("rls=%v: %v", rls, fields["error"])
			}
			switch fields["kind"] {
			case "step":
				steps++
			case "run":
				runs++
				if fields["hits"].(float64) != 0 {
					t.Errorf("rls=%v: an empty database answered hits", rls)
				}
			}
		}
		modes := 1
		if rls {
			modes = 2
		}
		if want := modes * 3 * len(searches) * 2; runs != want {
			t.Errorf("rls=%v: %d runs, want %d", rls, runs, want)
		}
		if want := modes * 3 * len(searches) * len(summarySteps); steps != want {
			t.Errorf("rls=%v: %d step lines, want %d", rls, steps, want)
		}
	}
}
