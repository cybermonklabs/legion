package record

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

// JudgedTables is judgedTables for the external test package, which runs an admission judgement
// (internal/blockers imports this package, so only record_test can call one) and holds its reads to
// the list (TestAnAdmissionJudgementReadsOnlyTheJudgedTables).
var JudgedTables = judgedTables

// StepRoleSQL is stepRoleSQL for the external test package, whose test of a run's role reads the
// role of the issue's open run of a step as the issue's read takes it
// (TestARunKeepsItsRoleWhenALaterVersionChangesItsPlace).
var StepRoleSQL = stepRoleSQL

// The scaffold and the fixtures this package's tests share, for the tests of the external test
// package (record_test), which seed through recordtest.SeedAt and take the one body of each of
// these rather than a copy (record_test's external_test.go names each under its own name again):
// the scaffold of scaffold_test.go, putRoot (root_ask_test.go), architectToken
// (owning_architect_test.go), claimRow and claimHeldBy (outbox_waiting_test.go), podWaitIssue,
// podWaitText, podWaitStart, awaitsPodSince and queueWaitingChecker (outbox_awaits_pod_test.go),
// taskOf (plan_branch_test.go), runFixtureTx (worker_claim_test.go), runStart, start, runTask and
// end (step_starts_test.go), storedReaderRun (news_holders_test.go), keyedPullRequest
// (pull_request_key_test.go), renameFixture (rename_test.go), and the fixtures of
// shared_fixtures_test.go.
var (
	EmptyStore          = emptyStore
	MigratedStore       = migratedStore
	InTx                = inTx
	Must                = must
	IssueFixture        = issueFixture
	ReadIssue           = readIssue
	Written             = written
	WrittenAll          = writtenAll
	ForgetNothing       = forgetNothing
	SameInstant         = sameInstant
	SameProductionCheck = sameProductionCheck
	ClosedIssueFixture  = closedIssueFixture
	OutboxKeys          = outboxKeys
	RowsText            = rowsText
	PutRoot             = putRoot
	ArchitectToken      = architectToken
	ClaimRow            = claimRow
	ClaimHeldBy         = claimHeldBy
	PodWaitStart        = podWaitStart
	AwaitsPodSince      = awaitsPodSince
	QueueWaitingChecker = queueWaitingChecker
	TaskOf              = taskOf
	RunFixtureTx        = runFixtureTx
	RunStartOf          = runStart
	StartRunAt          = start
	RunTask             = runTask
	EndOpenRun          = end
	StoredReaderRun     = storedReaderRun
	KeyedPullRequest    = keyedPullRequest
	RenameFixture       = renameFixture
	PlanGivenAt         = planGivenAt
	OwnersPlan          = ownersPlan
	PutPlan             = putPlan
	JoinedPlan          = joinedPlan
	ImplementerSteps    = implementerSteps
	AtFirstStep         = atFirstStep
	ReadPlan            = readPlan
	SettledHeadsAt      = settledHeadsAt
	SettledEntry        = settledEntry
	ChainIssue          = chainIssue
	RecordOf            = recordOf
	InLine              = inLine
	KeysOf              = keysOf
)

const (
	PodWaitIssue = podWaitIssue
	PodWaitText  = podWaitText
	PlanOwner    = planOwner
	OtherOwner   = otherOwner
	PlanIssue    = planIssue
	PlanAuthor   = planAuthor
	PlanStepOne  = planStepOne
	Unrecorded   = unrecorded
)

// PhaseRowsStore is phaseRowsStore (worker_claim_test.go) for the external test package, whose
// stores embed it, and PhaseRowsStoreOf is the one of no phases row whose EntryRuns answers runs.
type PhaseRowsStore = phaseRowsStore

func PhaseRowsStoreOf(runs []Run) PhaseRowsStore { return phaseRowsStore{runs: runs} }

// WithoutReadBy removes only the read provenance, preserving every other pull request field.
func WithoutReadBy(pr PullRequest) PullRequest {
	pr.readBy = ""
	return pr
}

// ReadRunningRows is the plan rows of the running steps of issue as its read reads them
// (readStepRows over runningStepsSQL), and whether it stands on plan rows.
func ReadRunningRows(ctx context.Context, tx pgx.Tx, issue Issue) ([]pods.RunningRow, bool, error) {
	return readStepRows(ctx, tx, runningStepsSQL, "the running steps", issue)
}
