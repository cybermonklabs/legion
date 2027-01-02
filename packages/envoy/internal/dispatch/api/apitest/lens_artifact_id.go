//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func MovePartOf(t *testing.T, database *store.Store, issue, kind, id, toKind, toID string, caused bool) {
	t.Helper()
	ctx := context.Background()
	place, err := graphstore.CurrentOut(ctx, database.Pool, kind, id, []string{graphstore.TuplePartOf})
	if err != nil || len(place) != 1 {
		t.Fatalf("the node %s %s stands on %v (%v), want one parent to move it from", kind, id, place, err)
	}
	moved := graphstore.Tuple{
		FromKind: kind, FromID: id, Kind: graphstore.LinkPartOf, ToKind: place[0].ToKind, ToID: place[0].ToID,
		At: time.Now().UTC(), Who: model.BrowserActor("alice"), SourceEvent: graphstore.NoEvent,
	}
	placed := moved
	placed.ToKind, placed.ToID, placed.Asserted = toKind, toID, true
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if !caused {
			return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{moved, placed})
		}
		write := graphstore.PlanUncaused(nil, []graphstore.Tuple{moved, placed})
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, write)
			return nil
		}); err != nil {
			return err
		}
		event, err := appendIssueEventDirectly(ctx, tx, issue, kind+".moved", model.Artifact{ArtifactLookup: documentwire.ArtifactLookup{ID: id}})
		if err != nil {
			return err
		}
		return graphstore.Caused(ctx, tx, write, event)
	}); err != nil {
		t.Fatalf("move %s %s from %s %s to %s %s: %v", kind, id, moved.ToKind, moved.ToID, toKind, toID, err)
	}
}

func RowWords(id string) string {
	if id == "" {
		return "none"
	}
	return id
}
