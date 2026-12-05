package store

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/migrationtime"
)

// The broker's runner applies every migration of its set in one transaction, each through
// pgmigrate's Report point (Locking.Exec): with an observer set, migrating an empty schema gives one
// run for each migration of the set, in version order, each naming the store's database and none
// failed; with none set it gives none, so an observer set afterwards finds nothing of them.
func TestMigrateReportsEachMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	ctx := context.Background()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	want := make([]int64, len(migrations))
	for i, migration := range migrations {
		want[i] = int64(migration.Version)
	}
	observe := func(t *testing.T, database string) func() []migrationtime.Run {
		var mu sync.Mutex
		var runs []migrationtime.Run
		previous := migrationtime.Observe(func(run migrationtime.Run) {
			if run.Database != database {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			runs = append(runs, run)
		})
		t.Cleanup(func() { migrationtime.Observe(previous) })
		return func() []migrationtime.Run {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(runs)
		}
	}
	t.Run("with an observer", func(t *testing.T) {
		s := emptySchemaStore(t)
		database := s.Pool.Config().ConnConfig.Database
		runs := observe(t, database)
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		got := runs()
		versions := make([]int64, len(got))
		for i, run := range got {
			versions[i] = run.Version
			if run.Failed {
				t.Errorf("run %+v reported failed after a migration that succeeded", run)
			}
		}
		if !slices.Equal(versions, want) {
			t.Fatalf("runs reported for %s are of versions %v, want one for each migration of the set: %v", database, versions, want)
		}
	})
	t.Run("with none", func(t *testing.T) {
		s := emptySchemaStore(t)
		previous := migrationtime.Observe(nil)
		t.Cleanup(func() { migrationtime.Observe(previous) })
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate with no observer: %v", err)
		}
		if got := observe(t, s.Pool.Config().ConnConfig.Database)(); len(got) != 0 {
			t.Errorf("an observer set after the migrations was given %+v, want nothing", got)
		}
	})
}
