package store

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"
)

// OpenLatestMigratedTestStore returns a store on a fresh database carrying every embedded
// migration, cloned from the package's template cache. External store_test tests call this
// because package store's TestMain manages migratedTemplates rather than storetest.Main.
func OpenLatestMigratedTestStore(t *testing.T) *Store {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	latest := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number > latest {
			latest = number
		}
	}
	if latest == 0 {
		t.Fatal("no embedded up migration found")
	}
	return openMigratedTestStore(t, latest)
}
