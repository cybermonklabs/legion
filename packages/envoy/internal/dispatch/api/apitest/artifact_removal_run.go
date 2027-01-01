//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type RunDocumentRig struct {
	Handler  http.Handler
	Database *store.Store
	Issue    string
	Run      string
}

var RunDocumentAuthor = model.Actor{Kind: "user", ID: "alice"}

func (r RunDocumentRig) IntoRun(t *testing.T, what string) []string {
	t.Helper()
	ctx := context.Background()
	edges, err := refs.Edges(ctx, r.Database.Pool, RecordedReader(t, r.Database.Pool, RunDocumentAuthor), refs.Query{Direction: "in", Kind: graphstore.KindInteraction, ID: r.Run})
	if err != nil {
		t.Fatalf("%s: read alice's ?to= of her run: %v", what, err)
	}
	counts, err := refs.BacklinkCounts(ctx, r.Database.Pool, RunDocumentAuthor, graphstore.KindInteraction, []string{r.Run}, nil)
	if err != nil {
		t.Fatalf("%s: count the run's backlinks as alice: %v", what, err)
	}
	var from []string
	for _, edge := range edges {
		from = append(from, edge.Kind+" "+edge.Node.Kind+"/"+edge.Node.ID)
	}
	slices.Sort(from)
	t.Logf("%s: the run's backlink count is %d, and its ?to= lists %v", what, counts[r.Run], from)
	if counts[r.Run] != len(edges) {
		t.Errorf("%s: the run's backlink count is %d and its ?to= lists %d edge(s), %v: a count is the list behind it",
			what, counts[r.Run], len(edges), from)
	}
	return from
}

func (r RunDocumentRig) OutOfDocument(t *testing.T, what, documentID string) []string {
	t.Helper()
	to := ChangedByRunOutOf(t, r.Database, graphstore.KindArtifact, documentID)
	t.Logf("%s: the ?from= of document %s lists the changed_by_run edges to %v", what, documentID, to)
	return to
}

func (r RunDocumentRig) StoredNode(t *testing.T, what, refKey string) (string, []graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, r.Database.Pool, graphstore.KindArtifact, refKey)
	if err != nil || !held {
		t.Fatalf("%s: read the node of %s: held=%t, %v", what, refKey, held, err)
	}
	changed, err := graphstore.CurrentOut(ctx, r.Database.Pool, graphstore.KindArtifact, refKey, []string{graphstore.TupleChangedByRun})
	if err != nil {
		t.Fatalf("%s: read the changed_by_run out of %s: %v", what, refKey, err)
	}
	return node.State, changed
}

func (r RunDocumentRig) MadeForRun(t *testing.T) model.Artifact {
	t.Helper()
	made := RequestForRun(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue+"/artifacts", map[string]any{"name": "notes.md"}, "alice", r.Run)
	if made.Code != http.StatusCreated {
		t.Fatalf("make the blank document under the run's header: status=%d body=%s", made.Code, made.Body.String())
	}
	document := DecodeBody[UploadedArtifact](t, made).Artifact
	if want := []string{graphstore.TupleChangedByRun + " artifact/" + document.ID}; !slices.Equal(r.IntoRun(t, "after the run made the document"), want) {
		t.Fatalf("alice's ?to= of her run does not list %v, the document the run made", want)
	}
	if want := []string{graphstore.KindInteraction + "/" + r.Run}; !slices.Equal(r.OutOfDocument(t, "after the run made the document", document.ID), want) {
		t.Fatalf("alice's ?from= of the document the run made does not list %v", want)
	}
	return document
}
