//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	KeptCauseMoveStatement = "with incoming as ("
	// GraphInputLockStatement takes the stored nodes that a graph write names, by kind and id as the write itself does.
	GraphInputLockStatement = "select public.dispatch_lock_graph_inputs("
)

func HoldNodeRow(kind string, id *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run StoreWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ StoreWriterRun) {
		t.Helper()
		HoldRow(t, ctx, holder, `select 1 from graph_nodes where kind = '`+kind+`' and id = $1 for update`, *id)
	}
}

const heldEventIDs = 64

func HoldGoneTupleUnderTheNextEvents(refKey *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, run StoreWriterRun) {
	return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ StoreWriterRun) {
		t.Helper()
		HoldStateUnderTheNextEvents(t, ctx, holder, graphstore.KindArtifact, *refKey, graphstore.StateGone)
	}
}

// HoldStateUnderTheNextEvents holds the tuple that states state of the node under each of the next events, so a write
// waits only where it appends that tuple, and not at an earlier statement that writes graph_tuples.
func HoldStateUnderTheNextEvents(t *testing.T, ctx context.Context, holder pgx.Tx, kind, id, state string) {
	t.Helper()
	var drawn int64
	if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
		t.Fatalf("draw the next id of the events sequence: %v", err)
	}
	at := time.Now().UTC()
	tuples := make([]graphstore.Tuple, heldEventIDs)
	for index := range tuples {
		tuples[index] = graphstore.Tuple{
			FromKind: kind, FromID: id, Attribute: graphstore.AttributeState,
			ToKind: graphstore.KindValue, ToID: state,
			At: at, Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: drawn + 1 + int64(index), Asserted: true,
		}
	}
	if err := graphstore.Write(ctx, holder, nil, tuples); err != nil {
		t.Fatalf("hold the %s tuple of %s %s under events %d to %d: %v", state, kind, id, drawn+1, drawn+heldEventIDs, err)
	}
}
