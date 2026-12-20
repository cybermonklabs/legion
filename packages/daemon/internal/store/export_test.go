package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion), plan_tasks.join_return_targets
// (joinReturnTargetsVersion) and plan_member_waits (memberAgentWaitsVersion), which this release's
// run and plan readers name. A test that reads the daemon's state through internal/projection
// cannot be part of this package, since projection imports internal/api, which imports this
// package, so such a test is store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion    = savedStartPullVersion
	CoreAgentWaitVersion     = coreAgentWaitVersion
	JoinReturnTargetsVersion = joinReturnTargetsVersion
	MemberAgentWaitsVersion  = memberAgentWaitsVersion
)

const PullRequestDraftVersion = 20261212225005
