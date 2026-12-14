package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion), every migration above a version applied in stamp order (applyAfter), and the
// version of the migration that adds the saved-start pull-request columns this release's run
// readers name (savedStartPullVersion). A test that reads the daemon's state through
// internal/projection cannot be part of this package, since projection imports internal/api, which
// imports this package, so such a test is store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
	ApplyAfter     = applyAfter
)

const SavedStartPullVersion = savedStartPullVersion
