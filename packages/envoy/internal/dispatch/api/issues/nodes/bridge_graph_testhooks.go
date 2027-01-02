//go:build testhooks

package nodes

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ClosureSettingsForTest = closureSettings

func NewNodeSnapshotForTest(f NodeSnapshotFieldsForTest) *nodeSnapshot {
	return &nodeSnapshot{
		state: f.State, text: f.Text, underKind: f.UnderKind, underID: f.UnderID, place: f.Place, revision: f.Revision,
		author: f.Author, fields: f.Fields, serves: f.Serves, informedBy: f.InformedBy,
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
	Serves, InformedBy                               []string
}

func QueueNodeStateChangedForTest(v *core.Server, ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	return Of(v).queueNodeStateChanged(ctx, tx, writer, issue, kind, id, previous)
}

var SetStatementBudgetForTest = setStatementBudget

func JudgeKeptNodeForTest(ctx context.Context, server *core.Server, request *routing.Request, stored []byte) error {
	_, err := nodeHandlers{func() *core.Server { return server }}.judgeKept(ctx, request, stored)
	return err
}
