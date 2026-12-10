package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore) and the embedded migrations
// applied through a version (migrateThrough). A test that reads the daemon's state through
// internal/projection cannot be part of this package, since projection imports internal/api, which
// imports this package, so such a test is store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
)
