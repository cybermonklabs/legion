package store

// The projection tests use store_test because projection imports api, which imports store.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion      = savedStartPullVersion
	CoreAgentWaitVersion       = coreAgentWaitVersion
	PullRequestApprovalVersion = pullRequestApprovalVersion
	StartFreshVersion          = startFreshVersion
)

const PullRequestDraftVersion = 20261212225005

const AttestationBlockIdentityVersion = 20261221105704
