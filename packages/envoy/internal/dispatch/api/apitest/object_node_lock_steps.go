//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const KeptCauseMoveStatement = "with incoming as ("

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
		var drawn int64
		if err := holder.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`).Scan(&drawn); err != nil {
			t.Fatalf("draw the next id of the events sequence: %v", err)
		}
		at := time.Now().UTC()
		tuples := make([]graphstore.Tuple, heldEventIDs)
		for index := range tuples {
			tuples[index] = graphstore.Tuple{
				FromKind: graphstore.KindArtifact, FromID: *refKey, Kind: graphstore.AttributeState,
				ToKind: graphstore.KindValue, ToID: graphstore.StateGone,
				At: at, Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: drawn + 1 + int64(index), Asserted: true,
			}
		}
		if err := graphstore.Write(ctx, holder, nil, tuples); err != nil {
			t.Fatalf("hold the gone tuple of %s under events %d to %d: %v", *refKey, drawn+1, drawn+heldEventIDs, err)
		}
	}
}
