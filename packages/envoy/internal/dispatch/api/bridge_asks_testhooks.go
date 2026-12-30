//go:build testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskEditReadsForTest = askEditReads

var AskEventKindsForTest = askEventKinds

var AskOptionReadsForTest = askOptionReads

func AskReadAskThreadForTest(v *askRead) *askThread { return &v.askThread }

func AskV2ReadArgumentsForTest(v *askV2Read) []any { return v.arguments }

type AskV2ReadForTest = askV2Read

var BuiltDisplayTreeForTest = builtDisplayTree

func CheckStateAtCiJobNameForTest(v *checkStateAt) *string { return &v.ciJobName }

func CheckStateAtCiLogURLForTest(v *checkStateAt) *string { return &v.ciLogURL }

func CheckStateAtCiResultForTest(v *checkStateAt) *string { return &v.ciResult }

type DecisionDeciderForTest = decisionDecider

type DecisionEntryNodeForTest = decisionEntryNode

var DirectPersonLoginForTest = directPersonLogin

const EventPayloadPrefixForTest = eventPayloadPrefix

var FailedAttemptTimesQueryForTest = failedAttemptTimesQuery

var IncludedPageDefaultForTest = includedPageDefault

var MyRepliesPageArgsForTest = myRepliesPageArgs

func NewReasoningPointerForTest(f ReasoningPointerFieldsForTest) *reasoningPointer {
	return &reasoningPointer{action: f.Action, issue: f.Issue, pointer: f.Pointer}
}

var ParseThreadPageForTest = parseThreadPage

const PlanHolderIssueLockWaitForTest = planHolderIssueLockWait

type PlanTaskCancellationForTest = planTaskCancellation

const ProjectPlansLimitMaxForTest = projectPlansLimitMax

func QuestionMapReadHooksAfterScopeForTest(v *questionMapReadHooks) *func() { return &v.afterScope }

func QuestionMapReadHooksBeforeCopyForTest(v *questionMapReadHooks) *func() { return &v.beforeCopy }

func QuestionMapReadHooksBeforeCopySnapshotForTest(v *questionMapReadHooks) *func() {
	return &v.beforeCopySnapshot
}

var QuestionSourceKindsForTest = questionSourceKinds

var QueueApprovalGatesForTest = queueApprovalGates

var QueueMyReplyPageDetailsForTest = queueMyReplyPageDetails

type ReasoningAuthorForTest = reasoningAuthor

func ReasoningNodeAttributesForTest(v *reasoningNode) *graphstore.Attributes { return &v.attributes }

func ReasoningNodeIdForTest(v *reasoningNode) string { return v.id }

func ReasoningNodeKindForTest(v *reasoningNode) string { return v.kind }

func ReasoningNodeTuplesForTest(v *reasoningNode) *[]graphstore.Tuple { return &v.tuples }

type ReasoningPointerFieldsForTest struct {
	Action  string
	Issue   string
	Pointer graphstore.Tuple
}

var ScanCommentForTest = scanComment

var SelectThreadsForTest = selectThreads

var SelectedThreadsIdsForTest = selectedThreads.ids

var ServerAskFollowerActorForTest = (*server).askFollowerActor

var ServerAskV2RowsForTest = (*server).askV2Rows

var ServerProjectEventRelationshipsForTest = (*server).projectEventRelationships

var ServerScanMyAgentRowsForTest = (*server).scanMyAgentRows

var ServerScanMyReplyRowsForTest = (*server).scanMyReplyRows

var ShapedAsksForTest = shapedAsks

const SourceQuestionsCacheControlForTest = sourceQuestionsCacheControl

var StoppedAtForTest = stoppedAt

func TaskGateResultSnapshotForTest(v *taskGateResult) *workflowstore.TaskWorkflow { return v.snapshot }

var V2AskListForTest = v2AskList

var WriteReasoningPointerForTest = writeReasoningPointer
