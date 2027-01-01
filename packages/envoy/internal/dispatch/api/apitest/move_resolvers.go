//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PlantMovedToAsk(t *testing.T, database *store.Store, from, ask string) {
	t.Helper()
	PlantMovedTo(t, database, from, graphstore.KindAsk, ask)
}

// PlantMovedTo writes a moved_to from the block address from (<ref_key>#<block id>) to the node
// kind and id, as the conversion of a block does.
func PlantMovedTo(t *testing.T, database *store.Store, from, kind, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move to the %s: %v", kind, err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: from, Kind: graphstore.TupleMovedTo,
		ToKind: kind, ToID: id,
		At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("plant the move to the %s: %v", kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the move to the %s: %v", kind, err)
	}
}
