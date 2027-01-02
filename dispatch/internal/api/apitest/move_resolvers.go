//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func PlantMovedToAsk(t *testing.T, database *store.Store, from, ask string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move to the ask: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: from, Kind: graphstore.LinkMovedTo,
		ToKind: graphstore.KindAsk, ToID: ask,
		At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("plant the move to the ask: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the move to the ask: %v", err)
	}
}
