package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A document's delete keeps its row and marks it, and makes no statement of its node: the node
// stays live in the store, caused by the document's artifact.created, as a deleted comment's node
// stays (post_corrections_graph_test.go), and every read of it reads the row's mark beside it. Its
// restore clears the mark and makes no statement either. So the node's state history is the one
// live statement its create made, through the delete and the restore, and the project census
// reads the store complete at each step.
//
// Its control is the delete stating the node gone, as the removal of an untouched document did:
// the node then reads gone under the artifact.removed event, and the census names the row's node
// gone while the row stands.
func TestADeletedDocumentsNodeStaysLiveThroughItsDeleteAndItsRestore(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RMV", "A document deleted and restored", "The spec.\n")

	document := emptyDocument(t, handler, issue.Key, "Scratch.md")
	created := artifactEvent(t, database, "artifact.created", document.ID)
	requireDocumentNode(t, database, document.RefKey, graphstore.StateLive, created)

	for _, step := range []struct {
		what string
		run  func()
	}{
		{"the delete", func() { removedDocument(t, handler, document.ID) }},
		{"the restore", func() { restoredDocument(t, handler, document.ID) }},
	} {
		step.run()
		requireDocumentNode(t, database, document.RefKey, graphstore.StateLive, created)
		history, err := graphstore.History(context.Background(), database.Pool, graphstore.KindArtifact, document.RefKey, graphstore.AttributeState)
		if err != nil || len(history) != 1 {
			t.Fatalf("after %s the state history of %s is %+v (%v), want the one live statement its create made", step.what, document.RefKey, history, err)
		}
		requireProjectsComplete(t, database)
	}
}

// requireDocumentNode fails unless the document node at refKey is in state, caused by event, and
// states that state as its newest state tuple under the same event (requireNode).
func requireDocumentNode(t *testing.T, database *store.Store, refKey, state string, event int64) {
	t.Helper()
	requireNode(t, database, graphstore.KindArtifact, refKey, state, event)
}

// requireNode fails unless the node of kind at id is in state, caused by event, and states that
// state as its newest state tuple under the same event, and answers that tuple.
func requireNode(t *testing.T, database *store.Store, kind, id, state string, event int64) graphstore.Tuple {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, kind, id)
	if err != nil || !held {
		t.Fatalf("the store holds no %s node of %s (held %t, %v)", kind, id, held, err)
	}
	if node.State != state || node.SourceEvent != event {
		t.Errorf("the %s node of %s is %s and caused by event %d, want %s and event %d", kind, id, node.State, node.SourceEvent, state, event)
	}
	history, err := graphstore.History(ctx, database.Pool, kind, id, graphstore.AttributeState)
	if err != nil || len(history) == 0 {
		t.Fatalf("read the state history of the %s node of %s: %d tuple(s), %v", kind, id, len(history), err)
	}
	newest := history[len(history)-1]
	if newest.ToID != state || newest.SourceEvent != event {
		t.Errorf("the newest state tuple of the %s node of %s states %s under event %d, want %s under event %d", kind, id, newest.ToID, newest.SourceEvent, state, event)
	}
	return newest
}

// artifactEvent is the id of the newest event of eventType whose payload carries the artifact id.
func artifactEvent(t *testing.T, database *store.Store, eventType, artifactID string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and payload->'artifact'->>'id' = $2 order by id desc limit 1
	`, eventType, artifactID).Scan(&id); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, artifactID, err)
	}
	return id
}
