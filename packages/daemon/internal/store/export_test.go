package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), draft, agent-wait, rerun, attestation and fresh-start columns the
// current record readers need. Tests that read the daemon's state through internal/projection
// belong to store_test: projection imports internal/api, which imports this package.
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
