//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SetScopedDocumentVisibility(t *testing.T, database *store.Store, refKey, visibility string) {
	t.Helper()
	SetScopedNodeVisibility(t, database, graphstore.KindArtifact, refKey, PrivateNodeAuthor(), visibility)
}

func SetScopedNodeVisibility(t *testing.T, database *store.Store, kind, id string, author model.Actor, visibility string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no node of %s %s", kind, id)
		}
		if node.MadeBy.Kind != author.Kind || node.MadeBy.ID != author.ID {
			return fmt.Errorf("the node of %s %s was made by %+v, not by %+v", kind, id, node.MadeBy, author)
		}
		node.Visibility = visibility
		node.SourceEvent = graphstore.NoEvent
		if visibility == graphstore.VisibilityAuthor {
			return graphseedtest.SeedAuthorOnly(ctx, tx, node)
		}
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("write %s %s's visibility %s: %v", kind, id, visibility, err)
	}
}
