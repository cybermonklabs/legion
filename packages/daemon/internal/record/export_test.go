package record

var JudgedTables = judgedTables

var (
	EmptyStore          = emptyStore
	MigratedStore       = migratedStore
	InTx                = inTx
	Must                = must
	ClaimWritten        = claimWritten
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

func WithoutReadBy(pr PullRequest) PullRequest {
	pr.readBy = ""
	return pr
}
