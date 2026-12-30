//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerEventsQueryForTest = AnswerEventsQuery

var AskEditReadsForTest = AskEditReads

var AskEventKindsForTest = askEventKinds

var AskOptionReadsForTest = AskOptionReads

func AskReadAskThreadForTest(v *AskRead) *AskThread { return &v.AskThread }

func AskV2ReadArgumentsForTest(v *AskV2Read) []any { return v.Arguments }

type AskV2ReadForTest = AskV2Read

var BuiltDisplayTreeUnderForTest = builtDisplayTreeUnder

var DirectPersonLoginForTest = DirectPersonLogin

const EventPayloadPrefixForTest = eventPayloadPrefix

var FailedAttemptTimesQueryForTest = failedAttemptTimesQuery

var IncludedPageDefaultForTest = includedPageDefault

func NewReasoningPointerForTest(f ReasoningPointerFieldsForTest) *ReasoningPointer {
	return &ReasoningPointer{Action: f.Action, Issue: f.Issue, Pointer: f.Pointer}
}

var ParseThreadPageForTest = ParseThreadPage

const PlanHolderIssueLockWaitForTest = planHolderIssueLockWait

type PlanTaskCancellationForTest = PlanTaskCancellation

func QuestionMapReadHooksAfterScopeForTest(v *QuestionMapReadHooks) *func() { return &v.AfterScope }

func QuestionMapReadHooksBeforeCopyForTest(v *QuestionMapReadHooks) *func() { return &v.BeforeCopy }

func QuestionMapReadHooksBeforeCopySnapshotForTest(v *QuestionMapReadHooks) *func() {
	return &v.BeforeCopySnapshot
}

var QuestionSourceKindsForTest = QuestionSourceKinds

var QueueApprovalGatesForTest = QueueApprovalGates

type ReasoningAuthorForTest = ReasoningAuthor

func ReasoningNodeAttributesForTest(v *ReasoningNode) *graphstore.Attributes { return &v.Attributes }

func ReasoningNodeIdForTest(v *ReasoningNode) string { return v.Id }

func ReasoningNodeKindForTest(v *ReasoningNode) string { return v.Kind }

func ReasoningNodeTuplesForTest(v *ReasoningNode) *[]graphstore.Tuple { return &v.Tuples }

type ReasoningPointerFieldsForTest struct {
	Action  string
	Issue   string
	Pointer graphstore.Tuple
}

var ScanCommentForTest = ScanComment

var SelectThreadsForTest = SelectThreads

var SelectedThreadsIdsForTest = selectedThreads.Ids

var StoppedAtForTest = stoppedAt

var V2AskListForTest = V2AskList

var WriteReasoningPointerForTest = WriteReasoningPointer
