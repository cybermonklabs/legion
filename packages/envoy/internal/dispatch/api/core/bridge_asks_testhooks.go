//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskEventKindsForTest = askEventKinds

const EventPayloadPrefixForTest = eventPayloadPrefix

func NewReasoningPointerForTest(f ReasoningPointerFieldsForTest) *ReasoningPointer {
	return &ReasoningPointer{Action: f.Action, Issue: f.Issue, Pointer: f.Pointer}
}

const PlanHolderIssueLockWaitForTest = planHolderIssueLockWait

type PlanTaskCancellationForTest = PlanTaskCancellation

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

var WithGoingMutationForTest = withGoingMutation

var WriteReasoningPointerForTest = WriteReasoningPointer
