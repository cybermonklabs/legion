package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// createdSpecWrites is the document service issue creation writes its spec through. It brackets
// the stage between the seed and the spec's reference index with two reads of pmdoc.ScanWork,
// which every markdown parse adds to: before is read the moment SeedText returns, after when
// IndexDocumentReferences, the next call the route makes on it, begins. Between the two stand the
// spec's version and its task count. stored is what the seed answered.
type createdSpecWrites struct {
	docs.API
	stored docs.Stored
	before uint64
	after  uint64
}

func (w *createdSpecWrites) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	stored, err := w.API.SeedText(ctx, artifactID, markdown, actor)
	w.stored, w.before = stored, pmdoc.ScanWork()
	return stored, err
}

func (w *createdSpecWrites) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	w.after = pmdoc.ScanWork()
	return w.API.IndexDocumentReferences(ctx, artifactID, version, markdown)
}

// TestTheTaskCountOfACreatedIssuesSpecComesFromTheSeedsTree holds that issue creation counts its
// spec's task items from the tree the seed rendered the stored markdown from (docs.Stored), and
// never reads that markdown again (createIssueFrom). The spec holds an ask block whose answered
// state and answerer the seed takes off, since the server owns those attributes, so the ledger
// holds no read-back of the stored markdown, and a count of that markdown would have to parse it.
// The two reads of pmdoc.ScanWork that bracket the stage are equal, and the issue reads the count
// of the seed's tree.
func TestTheTaskCountOfACreatedIssuesSpecComesFromTheSeedsTree(t *testing.T) {
	// Not parallel: pmdoc.ScanWork counts the whole process, and a top-level test that is not
	// parallel runs while every parallel test of the package waits.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	// Swapped in before the first request, so the create route writes through it.
	writes := &createdSpecWrites{API: served.deps.Docs}
	served.deps.Docs = writes

	const spec = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
		"Which of the two ships first?\n" +
		"\n" +
		"- [x] The release note, which ships\n" +
		":::\n" +
		"\n" +
		"- [ ] The migration, which waits\n"
	issue := createInteractionIssue(t, handler, "TASKS", "Counted at creation", spec)
	if writes.stored.Tree == nil {
		t.Fatalf("the seed answered no tree, so the count has nothing to read")
	}
	if writes.after == 0 {
		t.Fatalf("the route never indexed the spec's references, so the bracket closed nowhere")
	}
	if writes.before != writes.after {
		t.Errorf("the stage between the seed and the spec's index parsed markdown: pmdoc.ScanWork read %d when the seed returned, %d when the index began",
			writes.before, writes.after)
	}
	want := pmdoc.CountTasks(writes.stored.Tree)
	if (want != pmdoc.TaskProgress{Done: 1, Total: 2}) {
		t.Fatalf("the seed's tree holds %d of %d task items, want the two the spec writes, one of them checked", want.Done, want.Total)
	}
	wantCount(t, "tasks", progressOf(t, handler, issue.Key).Tasks, want.Done, want.Total)
}
