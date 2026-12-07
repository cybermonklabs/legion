package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This build's removal of a document states the document's node gone itself, so it leaves no row
// of the orphan sweep's queue (document_nodes_owed): the trigger of migration 20261207024210 owes
// the queue the document's address at the end of the row's delete, and the removal deletes that
// row in the batch that appends its artifact.removed event, in the same transaction. A second
// document of the issue, removed as the release before this one removes it, which states nothing,
// leaves its row, so the queue is read where the trigger fires.
//
// Its control is the removal's delete of its queue row taken out of removeArtifact's batch: one
// queue row then stays at the address this build's removal stated gone.
func TestThisBuildsRemovalLeavesNoRowInTheOrphanQueue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "OQR", "A document each build removes", "The spec.\n")

	here := emptyDocument(t, handler, issue.Key, "Removed here.md")
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+here.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("remove %s through the route: %d %s", here.ID, response.Code, response.Body.String())
	}
	there := emptyDocument(t, handler, issue.Key, "Removed there.md")
	removeAsTheReleaseBefore(t, database, there)

	owed := owedOrphanAddresses(t, database)
	if slices.Contains(owed, here.RefKey) {
		t.Errorf("this build's removal of %s left its row in document_nodes_owed, which holds %q: the removal states the node gone and owes the sweep nothing",
			here.RefKey, owed)
	}
	if !slices.Contains(owed, there.RefKey) {
		t.Errorf("the release before's removal of %s left no row in document_nodes_owed, which holds %q: the trigger did not fire, so this test proves nothing of the removal's own row",
			there.RefKey, owed)
	}
	if node := readDocumentNode(t, database, here.RefKey); node.State != graphstore.StateGone {
		t.Errorf("after this build's removal the node of %s is %+v, want it gone", here.RefKey, node)
	}
}

// owedOrphanAddresses is every address document_nodes_owed holds, in address order.
func owedOrphanAddresses(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select ref_key from document_nodes_owed order by ref_key`)
	if err != nil {
		t.Fatalf("read document_nodes_owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read document_nodes_owed: %v", err)
	}
	return owed
}
