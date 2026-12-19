package store

import "testing"

// migratedStore clones the template TestMain migrated, so the package's tests run the migration
// chain once rather than once per test. A migratedStore that ran the migrations itself would leave
// the count at 0, and one that rebuilt the template per call would raise it past 1.
func TestMigratedStoresShareOneMigrationRun(t *testing.T) {
	t.Parallel()
	migratedStore(t)
	migratedStore(t)
	if migratedStoreMigrations != 1 {
		t.Fatalf("two migrated stores ran the template's migration %d times, want 1", migratedStoreMigrations)
	}
}
