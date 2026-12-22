package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion), and the migration versions the current record code needs to read a
// partially migrated fixture. Tests that read the daemon's state through internal/projection
// belong to store_test: projection imports internal/api, which imports this package.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion          = savedStartPullVersion
	CoreAgentWaitVersion           = coreAgentWaitVersion
	EndedUnmergedVersion           = endedUnmergedVersion
	VerifyingOverVersion           = verifyingOverVersion
	PullRequestApprovalVersion     = pullRequestApprovalVersion
	CarriedTaskAttestationsVersion = carriedTaskAttestationsVersion
	StartFreshVersion              = startFreshVersion
	PlanTaskAttestsVersion         = planTaskAttestsVersion
)

const PullRequestDraftVersion = 20261212225005

const AttestationBlockIdentityVersion = 20261221105704
