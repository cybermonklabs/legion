//go:build testhooks

package core

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskEventKindsForTest = askEventKinds

const EventPayloadPrefixForTest = eventPayloadPrefix

var FailedAttemptTimesQueryForTest = failedAttemptTimesQuery

type GoingRouteMutationFieldsForTest struct {
	Following    *bool
	Item         string
	Keep         func(context.Context, pgx.Tx, *goingplan.Effect, int) error
	MadeDocument *goingplan.Effect
	Post         string
	Session      string
}

var IncludedPageDefaultForTest = includedPageDefault

func NewGoingRouteMutationForTest(f GoingRouteMutationFieldsForTest) *GoingRouteMutation {
	return &GoingRouteMutation{following: f.Following, Item: f.Item, Keep: f.Keep, MadeDocument: f.MadeDocument, post: f.Post, session: f.Session}
}

func NewReasoningPointerForTest(f ReasoningPointerFieldsForTest) *ReasoningPointer {
	return &ReasoningPointer{Action: f.Action, Issue: f.Issue, Pointer: f.Pointer}
}

const PlanHolderIssueLockWaitForTest = planHolderIssueLockWait

type PlanTaskCancellationForTest = PlanTaskCancellation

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

var V2AskListForTest = V2AskList

var WithGoingMutationForTest = withGoingMutation

var WriteReasoningPointerForTest = WriteReasoningPointer
