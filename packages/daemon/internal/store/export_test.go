package store

// The fixtures of this package's tests that the external test package (store_test) takes rather
// than copies: a store on an empty database of its own (emptyStore), the embedded migrations
// applied through a version (migrateThrough), one embedded migration applied out of stamp order
// (applyVersion) and the versions of the migrations that add the saved-start pull-request columns
// (savedStartPullVersion), the draft columns (PullRequestDraftVersion),
// plan_tasks.agent_wait_effect, ended_unmerged, verifying_over, branch_allocation, attests,
// start_fresh, merger_owed_entry, start_after_sign_off, started_base, start_sign_off_unproved and
// start_forward_ask, and issue_plans.carried_task_attestations and needs_unrecorded. This release's
// run and plan readers name those columns. A test that reads the daemon's state through internal/projection cannot be
// part of this package, since projection imports internal/api, which imports this package, so such
// a test is store_test's, and it runs under this package's TestMain.
var (
	EmptyStore     = emptyStore
	MigrateThrough = migrateThrough
	ApplyVersion   = applyVersion
)

const (
	SavedStartPullVersion           = savedStartPullVersion
	PullRequestDraftVersion         = 20261212225005
	CoreAgentWaitVersion            = coreAgentWaitVersion
	EndedUnmergedVersion            = endedUnmergedVersion
	VerifyingOverVersion            = verifyingOverVersion
	FixedTaskBranchesVersion        = fixedTaskBranchesVersion
	PlanTaskAttestsVersion          = planTaskAttestsVersion
	CarriedTaskAttestationsVersion  = carriedTaskAttestationsVersion
	StartFreshVersion               = startFreshVersion
	TaskMergerDebtsVersion          = taskMergerDebtsVersion
	AuxiliaryAttestationRunsVersion = auxiliaryAttestationRunsVersion
	EntrySignOffUnprovedVersion     = entrySignOffUnprovedVersion
	EntryForwardIntentVersion       = entryForwardIntentVersion
	PlanNeedsRecordedVersion        = planNeedsRecordedVersion
	TaskStartedBaseVersion          = taskStartedBaseVersion
)
