package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), later dependencies applied out of stamp order
// (applyVersion) and the versions the current record readers need. A test that reads the daemon's
// state through internal/projection belongs in store_test because projection imports internal/api,
// which imports this package.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion = savedStartPullVersion
	CoreAgentWaitVersion  = coreAgentWaitVersion
)

const PullRequestDraftVersion = 20261212225005
