//go:build testhooks

package nodes

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ClosureBoundHitForTest = closureBoundHit

func DecisionEntriesReadForTest() string {
	return decisionEntriesSQL(decisionMembersSQL(entryMembers(false)), "", false)
}

type DecisionEntryForTest = decisionEntry

var EntryFactKindsForTest = entryFactKinds

var ErrClosureBudgetSpentForTest = errClosureBudgetSpent

var GoneNodeUnderIssueQueryForTest = goneNodeUnderIssueQuery

type IssueConstraintsForTest = issueConstraints

type IssueDecisionsForTest = issueDecisions

func NewNodeStateWriteForTest(f NodeStateWriteFieldsForTest) *nodeStateWrite {
	return &nodeStateWrite{allowed: f.Allowed, at: f.At, issue: f.Issue, state: f.State, target: f.Target, who: f.Who}
}

func NewStateTargetForTest(f graphkit.StateTargetFieldsForTest) *stateTarget {
	return &stateTarget{address: f.Address, end: f.End, kind: f.Kind}
}

type NodeStateWriteFieldsForTest struct {
	Allowed func(stored graphstore.Node) error
	At      time.Time
	Issue   string
	State   string
	Target  stateTarget
	Who     model.Actor
}

type PointerWrittenForTest = pointerWritten

const ReferencesClosureBoundForTest = referencesClosureBound

func StateTargetAddressForTest(v *stateTarget) string { return v.address }

func StateTargetEndForTest(v *stateTarget) *graphkit.StoredEnd { return &v.end }

type StateTargetForTest = stateTarget

func StateTargetKindForTest(v *stateTarget) string { return v.kind }

func WriteNodeStateForTest(ctx context.Context, tx pgx.Tx, write nodeStateWrite) (graphstore.Node, string, error) {
	return writeNodeState(ctx, tx, graphstore.Writing(ctx, tx), write)
}

type ReferenceLinkReadForTest = ReferenceLinkRead
