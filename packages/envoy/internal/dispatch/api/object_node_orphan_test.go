package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The block-index tick's sweep states gone the node of a document a release before this one
// removed - its row went and its artifact.removed event was appended, and nothing stated the node
// gone - and leaves the node of a document this build deleted, whose row stays, marked. Two
// documents of one issue are taken away: one through this build's route, and one as the release
// before this one removes it, after which the sweep runs over both addresses
// (graphcensus.StateOrphanedGone). The deleted document's node is no orphan and is left live,
// with the one live statement its create made; the removed one's states live and then gone, the
// gone statement caused by its removal's event and stated by the block-index tick, since the
// removal event names the person. The two nodes agree in every field but their address and their
// state. The census reads the store complete.
//
// Its control is the sweep's gone statement caused at the sentinel: the swept node's gone
// statement then names no event, where its removal appended one.
func TestTheSweepStatesAnEarlierBuildsOrphanGoneAndLeavesADeletedDocumentsNode(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "SWP", "A document each build takes away", "The spec.\n")

	here := emptyDocument(t, handler, issue.Key, "Deleted here.md")
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+here.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("delete %s through the route: %d %s", here.ID, response.Code, response.Body.String())
	}
	hereCreated := artifactEvent(t, database, "artifact.created", here.ID)
	if err := graphcensus.StateOrphanedGone(ctx, database, here.RefKey); !errors.Is(err, graphcensus.ErrNotOrphaned) {
		t.Fatalf("sweep the node of the deleted %s = %v, want %v: its row stands", here.RefKey, err, graphcensus.ErrNotOrphaned)
	}

	there := emptyDocument(t, handler, issue.Key, "Removed there.md")
	thereRemoval := removeAsTheReleaseBefore(t, database, there)
	if err := graphcensus.StateOrphanedGone(ctx, database, there.RefKey); err != nil {
		t.Fatalf("sweep the orphaned node of %s: %v", there.RefKey, err)
	}

	deleted, swept := readDocumentNode(t, database, here.RefKey), readDocumentNode(t, database, there.RefKey)
	if deleted.Supertag != swept.Supertag || deleted.Visibility != swept.Visibility ||
		deleted.Project != swept.Project || !slices.Equal(deleted.Parties, swept.Parties) || deleted.MadeBy != swept.MadeBy ||
		deleted.State != graphstore.StateLive || swept.State != graphstore.StateGone {
		t.Errorf("the deleted node is %+v and the swept one %+v, want them alike but for their address, the first live and the second gone", deleted, swept)
	}
	requireDocumentNode(t, database, here.RefKey, graphstore.StateLive, hereCreated)
	if history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, here.RefKey, graphstore.AttributeState); err != nil || len(history) != 1 {
		t.Errorf("the state history of the deleted %s is %+v (%v), want the one live statement its create made", here.RefKey, history, err)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, there.RefKey, graphstore.AttributeState)
	if err != nil || len(history) != 2 || history[0].ToID != graphstore.StateLive || history[1].ToID != graphstore.StateGone {
		t.Fatalf("the state history of %s is %+v (%v), want live then gone", there.RefKey, history, err)
	}
	sweeper := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "dispatch-block-index"}}
	if gone := history[1]; gone.SourceEvent != thereRemoval || gone.Who.Kind != sweeper.Kind || gone.Who.ID != sweeper.ID || !gone.Asserted {
		t.Errorf("the gone statement of %s is %+v, want it asserted, caused by its removal %d and stated by %+v", there.RefKey, gone, thereRemoval, sweeper)
	}
	requireProjectsComplete(t, database)
}

// removeAsTheReleaseBefore removes the untouched document as a release before this one does, in
// a transaction of its own (deleteAsTheReleaseBefore), with no node written or stated gone. It
// answers the event's id.
func removeAsTheReleaseBefore(t *testing.T, database *store.Store, artifact model.Artifact) int64 {
	t.Helper()
	var removal int64
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) (err error) {
		removal, err = deleteAsTheReleaseBefore(context.Background(), tx, artifact)
		return err
	}); err != nil {
		t.Fatalf("remove %s as the release before does: %v", artifact.ID, err)
	}
	return removal
}

// deleteAsTheReleaseBefore is, in tx, the removal of the untouched document by a release before
// this one: the document's owner lock first, then the rows that removal took away
// (deleteArtifactRows) and an artifact.removed event naming it, as that release appends one
// (appendIssueEventDirectly). It answers the event's id.
func deleteAsTheReleaseBefore(ctx context.Context, tx pgx.Tx, artifact model.Artifact) (int64, error) {
	owners := events.OwnerRows{}
	owners.Add(*artifact.IssueKey, artifact.ID)
	if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
		return 0, err
	}
	if err := deleteArtifactRows(ctx, tx, artifact); err != nil {
		return 0, err
	}
	return appendIssueEventDirectly(ctx, tx, *artifact.IssueKey, "artifact.removed", artifact)
}

// readDocumentNode reads the document node at ref, which has to be there.
func readDocumentNode(t *testing.T, database *store.Store, ref string) graphstore.Node {
	t.Helper()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindArtifact, ref)
	if err != nil || !held {
		t.Fatalf("read the node of %s: held %t, %v", ref, held, err)
	}
	return node
}
