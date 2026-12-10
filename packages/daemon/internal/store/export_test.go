package store

import "testing"

// MigratedStore is migratedStore for this package's external tests (package store_test), which
// share its test binary and its TestMain: a clone of the database TestMain migrated once.
func MigratedStore(t *testing.T) *Store {
	t.Helper()
	return migratedStore(t)
}

// ExtractBlock is extractBlock for this package's external tests: the block an extract file
// carries under its `#` header.
func ExtractBlock(t *testing.T, name string) string {
	t.Helper()
	return extractBlock(t, name)
}
