//go:build testhooks

package issues

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ClosureSettingsForTest = closureSettings

const CodeAskHoldsStateForTest = codeAskHoldsState

const CodeInvalidPointerForTest = codeInvalidPointer

const CodeNotProposedForTest = codeNotProposed

const CodeSettleNotPermittedForTest = codeSettleNotPermitted

const CodeStateNotWritableForTest = codeStateNotWritable

var IssueProposedQueryForTest = issueProposedQuery

func NewNodeSnapshotForTest(f NodeSnapshotFieldsForTest) *nodeSnapshot {
	return &nodeSnapshot{
		state: f.State, text: f.Text, underKind: f.UnderKind, underID: f.UnderID, place: f.Place, revision: f.Revision,
		author: f.Author, fields: f.Fields, serves: f.Serves,
	}
}

func NodeActForTest(was *NodeSnapshotFieldsForTest, now NodeSnapshotFieldsForTest, writer model.Actor) string {
	var before *nodeSnapshot
	if was != nil {
		before = NewNodeSnapshotForTest(*was)
	}
	return nodeAct(before, *NewNodeSnapshotForTest(now), writer)
}

type NodeSnapshotFieldsForTest struct {
	Author                                           model.Actor
	Fields                                           map[string]string
	Place, Revision, State, Text, UnderID, UnderKind string
	Serves                                           []string
}

func QueueNodeStateChangedForTest(v *Server, ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	return v.queueNodeStateChanged(ctx, tx, writer, issue, kind, id, previous)
}

var SetStatementBudgetForTest = setStatementBudget
