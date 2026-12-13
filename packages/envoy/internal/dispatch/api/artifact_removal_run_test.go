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

// runDocumentRig is an issue of alice's and a run she asked, for a test to make a document under
// the run's header and then end the document.
type runDocumentRig struct {
	handler  http.Handler
	database *store.Store
	issue    string
	run      string
}

// runDocumentAuthor is alice, who asks the run of every runDocumentRig and reads what it changed.
var runDocumentAuthor = model.Actor{Kind: "user", ID: "alice"}

// newRunDocumentRig is a server of its own, with alice's issue on project and her run.
func newRunDocumentRig(t *testing.T, project string) runDocumentRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, project, "The issue a run makes a document on")
	// The run is the fixture's, recorded as the server's own work (store.WithSystemWork): no
	// request of alice's makes it, so no viewer of hers carries it.
	run, err := directServer(deps).recordGoingRequest(store.WithSystemWork(context.Background()), runDocumentAuthor, "", "Make a notes document on the issue.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	return runDocumentRig{handler: handler, database: database, issue: issue, run: run.ID}
}

// intoRun is what alice reads into the run, each edge of its ?to= as its kind and its from end's
// `<kind>/<id>`, sorted, and it fails unless the run's backlink count is the length of that list:
// a count is the list behind it.
func (r runDocumentRig) intoRun(t *testing.T, what string) []string {
	t.Helper()
	ctx := context.Background()
	edges, err := refs.Edges(ctx, r.database.Pool, runDocumentAuthor, refs.Query{Direction: "in", Kind: graphstore.KindInteraction, ID: r.run})
	if err != nil {
		t.Fatalf("%s: read alice's ?to= of her run: %v", what, err)
	}
	counts, err := refs.BacklinkCounts(ctx, r.database.Pool, runDocumentAuthor, graphstore.KindInteraction, []string{r.run}, nil)
	if err != nil {
		t.Fatalf("%s: count the run's backlinks as alice: %v", what, err)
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

// outOfDocument is each changed_by_run alice reads out of the document, its ?from= read by the
// document's uuid as GET /api/v1/references reads it, as the `<kind>/<id>` it ends at, sorted
// (changedByRunOutOf).
func (r runDocumentRig) outOfDocument(t *testing.T, what, documentID string) []string {
	t.Helper()
	to := changedByRunOutOf(t, r.database, graphstore.KindArtifact, documentID)
	t.Logf("%s: the ?from= of document %s lists the changed_by_run edges to %v", what, documentID, to)
	return to
}

// storedNode is the state of the node of the document at refKey and the changed_by_run tuples it
// states now.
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

// madeForRun makes a blank document named notes.md on the issue under the run's header, and fails
// unless the run is read in both directions as having made it: the run's ?to= lists the document
// by its uuid and the document's ?from= lists the run, so what a test then reads of the document's
// end proves something. The run's window is not moved ahead: this create is its one write, made
// at once inside the window its record gave it, so the run's row keeps the ends_at its node
// states and the census holds the two together.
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

// A document a write made for a run created, and that a person then deleted, is still the run's,
// counted and listed alike (spec requirement r-interaction, R4): the delete keeps the document's
// row and makes no node statement, so its node stays live and its
// changed_by_run stays asserted. Alice's run makes a blank document on her issue, which marks the
// document's node changed by the run: the run's ?to= lists the document, its count is that list,
// and the document's ?from= lists the run. Alice deletes the document: the run's ?to= still lists
// it and counts what it lists, the document's ?from= still lists the run, its node is live and
// states the one changed_by_run to the run, and the census reads zero differences. Her restore
// leaves each as it was. A read that left the deleted document out of the list and in the count,
// or the reverse, would part the count from the list behind it.
func TestARunListsAndCountsADocumentItMadeThroughItsDeleteAndItsRestore(t *testing.T) {
	t.Parallel()
	rig := newRunDocumentRig(t, "KEPT")
	document := rig.madeForRun(t)
	into := []string{graphstore.TupleChangedByRun + " artifact/" + document.ID}
	out := []string{graphstore.KindInteraction + "/" + rig.run}

	for _, step := range []struct {
		name string
		take func()
	}{
		{"after the delete", func() { removedDocument(t, rig.handler, document.ID) }},
		{"after the restore", func() { restoredDocument(t, rig.handler, document.ID) }},
	} {
		step.take()
		if listed := rig.intoRun(t, step.name); !slices.Equal(listed, into) {
			t.Errorf("%s alice's ?to= of her run lists %v, want %v: the run made the document, whose row and node stay", step.name, listed, into)
		}
		if listed := rig.outOfDocument(t, step.name, document.ID); !slices.Equal(listed, out) {
			t.Errorf("%s alice's ?from= of the document lists the run %v, want %v", step.name, listed, out)
		}
		if state, changed := rig.storedNode(t, step.name, document.RefKey); state != graphstore.StateLive || len(changed) != 1 ||
			changed[0].ToKind != graphstore.KindInteraction || changed[0].ToID != rig.run {
			t.Errorf("%s the node of %s is %s and states the changed_by_run %+v, want it live and stating the one to run %s",
				step.name, document.RefKey, state, changed, rig.run)
		}
		requireTheCensusAgreesOver(t, rig.database, step.name, graphstore.KindInteraction)
	}
}

// A document a write made for a run created, and that was then retired (docs.RetireDocument,
// R11 of cybermonklabs/legion#4173), is counted and listed alike by the run, in both directions. Alice's
// run makes a blank document on her issue, which the run's ?to= lists and its count counts, and
// whose ?from= lists the run. The document is retired: its node is stated gone, and its row, its
// slug and its ref_key stay, so no later document takes its node. The retirement retracts no
// changed_by_run, and none is owed: every read of the run's edges goes through graph_edges, whose
// tuple arm answers no relation out of a node that is gone (migration 20261126050002,
// `node.state <> 'gone'`), and the run's count holds each tuple only while the node it goes out of
// is not gone (refs' liveVisibleNodeOf), so the run's ?to= and its count both leave the document
// out, and its ?from= lists no run.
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
