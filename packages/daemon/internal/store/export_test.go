package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion), and the versions historical fixtures apply early for current run and plan readers.
// A test that reads the daemon's state through internal/projection cannot be part of this package:
// projection imports internal/api, which imports this package. It belongs in store_test and runs
// under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion      = savedStartPullVersion
	CoreAgentWaitVersion       = coreAgentWaitVersion
	PlanTaskAttestsVersion     = planTaskAttestsVersion
	StartFreshVersion          = startFreshVersion
	IndependentAttesterVersion = independentAttesterVersion
)

const PullRequestDraftVersion = 20261212225005
