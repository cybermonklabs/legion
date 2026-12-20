package store

import (
	"context"
	"testing"
)

// A Migrate of a database that records every migration opens one transaction, the read-only one
// that reads the recorded versions (recordedVersions), and none for any migration: it calls apply
// for none of them (migrate). The store's pool counts every transaction its connections begin
// (tracedStore).
//
// Control: take the read out of migrate, so that it calls apply for every migration, and the count
// is one transaction per migration, so this fails at the count's assertion.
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
