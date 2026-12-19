package record

// JudgedTables is judgedTables for the external test package, which runs an admission judgement
// (internal/blockers imports this package, so only record_test can call one) and holds its reads to
// the list (TestAnAdmissionJudgementReadsOnlyTheJudgedTables).
var JudgedTables = judgedTables

// The scaffold and the fixtures this package's tests share, for the tests of the external test
// package (record_test), which seed through recordtest.SeedAt and take the one body of each of
// these rather than a copy (record_test's external_test.go names each under its own name again):
// the scaffold of scaffold_test.go, putRoot (root_ask_test.go), architectToken
// (owning_architect_test.go), claimRow and claimHeldBy (outbox_waiting_test.go), podWaitIssue,
// podWaitText, podWaitStart, awaitsPodSince and queueWaitingChecker (outbox_awaits_pod_test.go),
// taskOf (plan_branch_test.go), floorOperationConnection and awaitFloorOperationLock
// (outbox_send_floors_test.go), and the fixtures of shared_fixtures_test.go.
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
	PlanGivenAt         = planGivenAt
	OwnersPlan          = ownersPlan
	PutPlan             = putPlan
	ReadPlan            = readPlan
	ChainIssue          = chainIssue
	RecordOf            = recordOf
	InLine              = inLine
	KeysOf              = keysOf

	FloorOperationConnection = floorOperationConnection
	AwaitFloorOperationLock  = awaitFloorOperationLock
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

// WithoutReadBy removes only the read provenance, preserving every other pull request field.
func WithoutReadBy(pr PullRequest) PullRequest {
	pr.readBy = ""
	return pr
}
