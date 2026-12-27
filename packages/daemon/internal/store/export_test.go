package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion), plan_tasks.start_fresh
// (startFreshVersion) and the existing pull request identities (existingPullRequestWorkVersion),
// which the current record reads. Tests that read state through internal/projection use the
// external package because projection imports internal/api, which imports store.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion          = savedStartPullVersion
	CoreAgentWaitVersion           = coreAgentWaitVersion
	StartFreshVersion              = startFreshVersion
	ExistingPullRequestWorkVersion = existingPullRequestWorkVersion
)

const PullRequestDraftVersion = 20261212225005
