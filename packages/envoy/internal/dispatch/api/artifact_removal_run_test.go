package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type runDocumentRig struct {
	handler  http.Handler
	database *store.Store
	issue    string
	run      string
	author   model.Actor
}

var runDocumentAuthor = model.Actor{Kind: "user", ID: "alice"}

func newRunDocumentRig(t *testing.T, project string) runDocumentRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, project, "The issue a run makes a document on")
	run, err := directServer(deps).recordGoingRequest(context.Background(), runDocumentAuthor, "", "Make a notes document on the issue.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	return runDocumentRig{handler: handler, database: database, issue: issue, run: run.ID, author: runDocumentAuthor}
}

func (r runDocumentRig) intoRun(t *testing.T, what string) []string {
	t.Helper()
	ctx := context.Background()
	edges, err := refs.Edges(ctx, r.database.Pool, recordedReader(t, r.database.Pool, r.author), refs.Query{Direction: "in", Kind: graphstore.KindInteraction, ID: r.run})
	if err != nil {
		t.Fatalf("%s: read the author's ?to= of the run: %v", what, err)
	}
	counts, err := refs.BacklinkCounts(ctx, r.database.Pool, r.author, graphstore.KindInteraction, []string{r.run}, nil)
	if err != nil {
		t.Fatalf("%s: count the run's backlinks as its author: %v", what, err)
	}
	var from []string
	for _, edge := range edges {
		from = append(from, edge.Kind+" "+edge.Node.Kind+"/"+edge.Node.ID)
	}
	slices.Sort(from)
	t.Logf("%s: the run's backlink count is %d, and its ?to= lists %v", what, counts[r.run], from)
	if counts[r.run] != len(edges) {
		t.Errorf("%s: the run's backlink count is %d and its ?to= lists %d edge(s), %v: a count is the list behind it",
			what, counts[r.run], len(edges), from)
	}
	return from
}

func (r runDocumentRig) outOfDocument(t *testing.T, what, documentID string) []string {
	t.Helper()
	to := changedByRunOutOf(t, r.database, graphstore.KindArtifact, documentID)
	t.Logf("%s: the ?from= of document %s lists the changed_by_run edges to %v", what, documentID, to)
	return to
}

func (r runDocumentRig) storedNode(t *testing.T, what, refKey string) (string, []graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, r.database.Pool, graphstore.KindArtifact, refKey)
	if err != nil || !held {
		t.Fatalf("%s: read the node of %s: held=%t, %v", what, refKey, held, err)
	}
	changed, err := graphstore.CurrentOut(ctx, r.database.Pool, graphstore.KindArtifact, refKey, []string{graphstore.TupleChangedByRun})
	if err != nil {
		t.Fatalf("%s: read the changed_by_run out of %s: %v", what, refKey, err)
	}
	return node.State, changed
}

func (r runDocumentRig) madeForRun(t *testing.T) model.Artifact {
	t.Helper()
	made := requestForRun(t, r.handler, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", map[string]any{"name": "notes.md"}, "alice", r.run)
	if made.Code != http.StatusCreated {
		t.Fatalf("make the blank document under the run's header: status=%d body=%s", made.Code, made.Body.String())
	}
	document := decodeBody[uploadedArtifact](t, made).Artifact
	if want := []string{graphstore.TupleChangedByRun + " artifact/" + document.ID}; !slices.Equal(r.intoRun(t, "after the run made the document"), want) {
		t.Fatalf("alice's ?to= of her run does not list %v, the document the run made", want)
	}
	if want := []string{graphstore.KindInteraction + "/" + r.run}; !slices.Equal(r.outOfDocument(t, "after the run made the document", document.ID), want) {
		t.Fatalf("alice's ?from= of the document the run made does not list %v", want)
	}
	return document
}

func TestARunListsAndCountsNoDocumentItMadeOnceThatDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	rig := newRunDocumentRig(t, "GONE")
	document := rig.madeForRun(t)

	removedDocument(t, rig.handler, document.ID)
	if listed := rig.intoRun(t, "after the removal"); len(listed) != 0 {
		t.Errorf("after the removal alice's ?to= of her run lists %v, want nothing: the document is gone", listed)
	}
	if state, changed := rig.storedNode(t, "after the removal", document.RefKey); state != graphstore.StateGone || len(changed) != 0 {
		t.Errorf("after the removal the node of %s is %s and states the changed_by_run %+v, want it gone and stating none",
			document.RefKey, state, changed)
	}
	requireTheCensusAgreesOver(t, rig.database, "after the removal", graphstore.KindInteraction)

	again := emptyDocument(t, rig.handler, rig.issue, "notes.md")
	if again.RefKey != document.RefKey || again.ID == document.ID {
		t.Fatalf("the document made again is %s at %s, want a new document at the removed one's %s, so it is the same node",
			again.ID, again.RefKey, document.RefKey)
	}
	if listed := rig.intoRun(t, "after the title was made again"); len(listed) != 0 {
		t.Errorf("after the title was made again alice's ?to= of her run lists %v, want nothing: the run made only the removed document",
			listed)
	}
	if listed := rig.outOfDocument(t, "after the title was made again", again.ID); len(listed) != 0 {
		t.Errorf("after the title was made again alice's ?from= of the new document lists the run %v, want none", listed)
	}
	if state, changed := rig.storedNode(t, "after the title was made again", again.RefKey); state != graphstore.StateLive || len(changed) != 0 {
		t.Errorf("after the title was made again the node of %s is %s and states the changed_by_run %+v, want it live and stating none",
			again.RefKey, state, changed)
	}
	requireTheCensusAgreesOver(t, rig.database, "after the title was made again", graphstore.KindInteraction)
}

func TestARunThatTheRemoverMayNotReadKeepsNoMarkOnTheDocument(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, "RUNOPEN")
	f.project(t, "RUNHIDE")
	author := model.Actor{Kind: "user", ID: accessOwner}
	run, err := directServer(f.deps).recordGoingRequest(store.WithSystemWork(t.Context()), author, "RUNHIDE", "Make a notes document on the issue.")
	if err != nil {
		t.Fatalf("record the run of the hidden project: %v", err)
	}
	rig := runDocumentRig{handler: f.handler, database: f.database, issue: issue, run: run.ID, author: author}
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	response := requestForRun(t, f.handler, http.MethodPost, artifacts, map[string]any{"name": "notes.md"}, accessOwner, run.ID)
	requireTaken(t, "make the document under the run's header", response, http.StatusCreated)
	document := decodeBody[uploadedArtifact](t, response).Artifact
	f.makePrivate(t, "RUNHIDE")
	const marks = `select count(*) from graph_tuples where kind = 'changed_by_run' and to_id = $1`
	if member, remover := f.countAs(t, accessOwner, marks, run.ID), f.countAs(t, accessFull, marks, run.ID); member != 1 || remover != 0 {
		t.Fatalf("the run's member reads %d marks and the remover %d, want 1 and 0: the removal below proves nothing else", member, remover)
	}

	removed := f.send(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, accessFull)
	requireTaken(t, "remove the document as a member who may not read the run", removed, http.StatusNoContent)
	if removed.Body.Len() != 0 {
		t.Errorf("the removal answers %s, want no body", removed.Body)
	}
	made := f.send(t, http.MethodPost, artifacts, map[string]any{"name": "notes.md"}, accessFull)
	requireTaken(t, "make the title again", made, http.StatusCreated)
	again := decodeBody[uploadedArtifact](t, made).Artifact
	if again.RefKey != document.RefKey || again.ID == document.ID {
		t.Fatalf("the document made again is %s at %s, want a new document at the removed one's %s, so it is the same node",
			again.ID, again.RefKey, document.RefKey)
	}
	if listed := rig.intoRun(t, "after the title was made again"); len(listed) != 0 {
		t.Errorf("a member of the run's project reads that the run changed %v, want nothing: it changed only the removed document", listed)
	}
	if state, changed := rig.storedNode(t, "after the title was made again", again.RefKey); state != graphstore.StateLive || len(changed) != 0 {
		t.Errorf("the node of %s is %s and states the changed_by_run %+v, want it live and stating none", again.RefKey, state, changed)
	}
}

func TestARunListsAndCountsNoDocumentItMadeOnceThatDocumentIsRetired(t *testing.T) {
	t.Parallel()
	rig := newRunDocumentRig(t, "RETIRED")
	document := rig.madeForRun(t)

	retireTestDocument(t, rig.database, document.ID)
	state, changed := rig.storedNode(t, "after the retirement", document.RefKey)
	t.Logf("after the retirement the node of %s is %s and states the changed_by_run %+v", document.RefKey, state, changed)
	if state != graphstore.StateGone {
		t.Fatalf("after the retirement the node of %s is %s, want gone", document.RefKey, state)
	}
	if listed := rig.intoRun(t, "after the retirement"); len(listed) != 0 {
		t.Errorf("after the retirement alice's ?to= of her run lists %v, want nothing: the document's node is gone", listed)
	}
	if listed := rig.outOfDocument(t, "after the retirement", document.ID); len(listed) != 0 {
		t.Errorf("after the retirement alice's ?from= of the document lists the run %v, want none: its node is gone", listed)
	}
}
