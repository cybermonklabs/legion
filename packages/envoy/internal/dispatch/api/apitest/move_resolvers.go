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
	PlantMovedTo(t, database, refs.BlockNodeKind, from, graphstore.KindAsk, ask)
}

func PlantMovedTo(t *testing.T, database *store.Store, fromKind, fromID, toKind, toID string) {
	t.Helper()
	plantMove(t, database, nil, model.Actor{Kind: "user", ID: "alice"}, fromKind, fromID, toKind, toID)
}

func PlantGoneMovedTo(t *testing.T, database *store.Store, fromKind, fromID, toKind, toID string) {
	t.Helper()
	node, found, err := graphstore.ReadAnyNode(context.Background(), database.Pool, fromKind, fromID)
	if err != nil || !found {
		t.Fatalf("read the %s %s: found %t, %v", fromKind, fromID, found, err)
	}
	who := model.BrowserActor("alice")
	node.State, node.Restates, node.KeepsCause, node.Changed = graphstore.StateGone, false, true, true
	node.MadeBy, node.MadeAt, node.SourceEvent = who, time.Now().UTC(), graphstore.NoEvent
	plantMove(t, database, []graphstore.Node{node}, who, fromKind, fromID, toKind, toID)
}

func plantMove(t *testing.T, database *store.Store, nodes []graphstore.Node, who model.Actor, fromKind, fromID, toKind, toID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move of %s %s: %v", fromKind, fromID, err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nodes, []graphstore.Tuple{{
		FromKind: fromKind, FromID: fromID, Kind: graphstore.LinkMovedTo,
		ToKind: toKind, ToID: toID,
		At: time.Now().UTC(), Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("plant the move of %s %s to %s %s: %v", fromKind, fromID, toKind, toID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the move of %s %s: %v", fromKind, fromID, err)
	}
}
