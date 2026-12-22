package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect, start_fresh, ended_unmerged and verifying_over
// (coreAgentWaitVersion, startFreshVersion, endedUnmergedVersion, verifyingOverVersion) and
// issue_plans.carried_task_attestations (carriedTaskAttestationsVersion). These are columns the
// current run and plan readers name. A test that reads the daemon's state through internal/projection
// cannot be part of this package, since projection imports internal/api, which imports this package.
// Such a test belongs to store_test and runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion          = savedStartPullVersion
	CoreAgentWaitVersion           = coreAgentWaitVersion
	StartFreshVersion              = startFreshVersion
	EndedUnmergedVersion           = endedUnmergedVersion
	VerifyingOverVersion           = verifyingOverVersion
	CarriedTaskAttestationsVersion = carriedTaskAttestationsVersion
)

const PullRequestDraftVersion = 20261212225005
