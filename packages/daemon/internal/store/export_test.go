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

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore) and the embedded migrations
// applied through a version (migrateThrough). A test that reads the daemon's state through
// internal/projection cannot be part of this package, since projection imports internal/api, which
// imports this package, so such a test is store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
)
