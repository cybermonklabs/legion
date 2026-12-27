package store

<<<<<<< HEAD
// The projection tests use store_test because projection imports api, which imports store.
||||||| merged common ancestors
// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion) and plan_tasks.start_fresh
// (startFreshVersion), which this release's run and plan readers name. A test that reads the
// daemon's state through internal/projection cannot be part of this package, since projection
// imports internal/api, which imports this package, so such a test is store_test's, and it runs
// under this package's TestMain.
=======
// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect (coreAgentWaitVersion), plan_tasks.start_fresh
// (startFreshVersion) and the existing pull request identities (existingPullRequestWorkVersion),
// which the current record reads. Tests that read state through internal/projection use the
// external package because projection imports internal/api, which imports store.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
<<<<<<< HEAD
	SavedStartPullVersion      = savedStartPullVersion
	CoreAgentWaitVersion       = coreAgentWaitVersion
	PullRequestApprovalVersion = pullRequestApprovalVersion
	StartFreshVersion          = startFreshVersion
||||||| merged common ancestors
	SavedStartPullVersion = savedStartPullVersion
	CoreAgentWaitVersion  = coreAgentWaitVersion
	StartFreshVersion     = startFreshVersion
=======
	SavedStartPullVersion          = savedStartPullVersion
	CoreAgentWaitVersion           = coreAgentWaitVersion
	StartFreshVersion              = startFreshVersion
	ExistingPullRequestWorkVersion = existingPullRequestWorkVersion
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
)

const PullRequestDraftVersion = 20261212225005

const AttestationPullsVersion = 20261221103934

const AttestationBlockIdentityVersion = 20261221211005
