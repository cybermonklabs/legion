package store

import (
	"context"
	"testing"
)

func TestMigrateOpensNoTransactionForAMigrationTheDatabaseRecords(t *testing.T) {
	t.Parallel()
	traced, begun := tracedStore(t, migratedStore(t), false)
	applied, err := traced.Migrate(context.Background())
	if err != nil || applied != 0 {
		t.Fatalf("Migrate of a database that records every migration = %d, %v; want 0 applied and no error", applied, err)
	}
	if got := begun.begun.Load(); got != 1 {
		t.Errorf("Migrate of a database that records every migration began %d transactions, want 1: the read of the recorded versions, and none for any migration", got)
	}
}
