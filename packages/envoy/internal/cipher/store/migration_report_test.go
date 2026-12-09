package store

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/migrationtime"
)

// The broker's production runner migrates an empty schema with an observer set or unset.
func TestMigrateReportsEachMigrationItApplies(t *testing.T) {
	// Not parallel: migrationtime.Observe sets the process's one observer.
	ctx := context.Background()
	_, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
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
		observe(t, database)
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	})
	t.Run("with none", func(t *testing.T) {
		s := emptySchemaStore(t)
		previous := migrationtime.Observe(nil)
		t.Cleanup(func() { migrationtime.Observe(previous) })
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("migrate with no observer: %v", err)
		}
	})
}
