package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// and the additive migrations present when a fixture seeds rows through the current store.
// State tests belong to store_test because projection imports api, which imports store.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion           = savedStartPullVersion
	CoreAgentWaitVersion            = coreAgentWaitVersion
	EndedUnmergedVersion            = endedUnmergedVersion
	VerifyingOverVersion            = verifyingOverVersion
	PlanTaskAttestsVersion          = planTaskAttestsVersion
	CarriedTaskAttestationsVersion  = carriedTaskAttestationsVersion
	StartFreshVersion               = startFreshVersion
	TaskMergerDebtsVersion          = taskMergerDebtsVersion
	AuxiliaryAttestationRunsVersion = auxiliaryAttestationRunsVersion
)

const PullRequestDraftVersion = 20261212225005

const AttestationBlockIdentityVersion = 20261221211005
const SubWorkflowsVersion = 20261222034520
const SubOwnerTasksVersion = 20261222052603
const PlanNeedsRecordedVersion = planNeedsRecordedVersion
const TaskStartedBaseVersion = taskStartedBaseVersion
