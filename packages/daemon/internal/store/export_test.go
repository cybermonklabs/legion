package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), later dependencies applied out of stamp order
// (applyVersion), and the versions current record readers need, including plan_tasks.start_fresh.
// Tests that use internal/projection belong in store_test because projection imports internal/api,
// which imports this package.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion = savedStartPullVersion
	CoreAgentWaitVersion  = coreAgentWaitVersion
	StartFreshVersion     = startFreshVersion
)

const PullRequestDraftVersion = 20261212225005
