package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion), the block IDs (AttestationBlockIdentityVersion)
// and plan_tasks.start_fresh (startFreshVersion). State tests belong to store_test because
// projection imports api, which imports this package.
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

const AttestationBlockIdentityVersion = 20261221211005
