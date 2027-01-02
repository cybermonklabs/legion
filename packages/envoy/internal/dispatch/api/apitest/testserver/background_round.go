//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// OneBackgroundRound runs each pass of the server's background work that can write a fact of an item,
// until the block index has read every event. The pass over the objects runs as if it were owed.
func OneBackgroundRound(t *testing.T, database *store.Store, documents *docs.Service) {
	t.Helper()
	ctx := t.Context()
	testwait.Until(t, "the block index to read every event", func() (string, bool) {
		if _, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatalf("one pass of the block index: %v", err)
		}
		var progress string
		var done bool
		if err := database.Pool.QueryRow(ctx, `
			select read.id || ' of ' || written.id, read.id >= written.id
			from (select coalesce(max(event_id), -1) as id from block_index_event_cursors) read, (select coalesce(max(id), 0) as id from events) written
		`).Scan(&progress, &done); err != nil {
			t.Fatalf("read how far the block index is: %v", err)
		}
		return progress, done
	})
	if _, err := database.Pool.Exec(ctx, `update block_index_event_cursors set object_nodes_owed_at = now()`); err != nil {
		t.Fatalf("owe the pass over the objects: %v", err)
	}
	if _, err := documents.ReconcileObjectNodes(ctx); err != nil {
		t.Fatalf("the pass over the objects: %v", err)
	}
	for _, queue := range []refs.OwedQueue{
		refs.RefsFormsOwed, refs.RefsOneSourceOwed, refs.RefsResultFormsOwed, refs.RefsStoreFormsOwed, refs.RefsDecisionsFormsOwed, refs.RefsGrammarOwed,
	} {
		if _, err := documents.ReconcileRefsForms(ctx, queue, refs.Owed{}, apitest.ZeroFormsMemo(documents.ReconcileRefsForms)); err != nil {
			t.Fatalf("one pass over the links that are owed: %v", err)
		}
	}
	if _, _, err := documents.ReconcileReferenceExcerpts(ctx); err != nil {
		t.Fatalf("one pass over the excerpts: %v", err)
	}
	if _, err := documents.FillAnchorArtifactSpellings(ctx); err != nil {
		t.Fatalf("one pass over the spelling of anchors: %v", err)
	}
	documents.ReconcileTaskProgress(ctx)
	usecases.MaintenancePassForTest(ctx, database.Pool)
}
