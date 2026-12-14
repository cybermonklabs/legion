package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion), and the versions of the migrations that add columns this release's readers name:
// the saved-start pull-request columns of the run readers (savedStartPullVersion) and the plan
// task's `serves` of the plan reader (approvalTransitionVersion). A test that reads the daemon's
// state through internal/projection cannot be part of this package, since projection imports
// internal/api, which imports this package, so such a test is store_test's, and it runs under this
// package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion     = savedStartPullVersion
	ApprovalTransitionVersion = approvalTransitionVersion
)
