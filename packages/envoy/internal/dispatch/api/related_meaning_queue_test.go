package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheRelatedCheckReachesItsNearestIssueAtItsOneProjectDepth(t *testing.T) {
	t.Parallel()
	const project = "HOME"
	query := (relatedRequest{Title: walkTwinCheckTitle, Text: walkTwinCheckText}).checkText()
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		embedder: embedder, meaningVectors: NewMeaningVectorResidency(), meaningVectorExactWindows: 1,
	})
	createSuggestionProject(t, handler, project)
	served.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == "issue" {
			kind.L, kind.D, kind.OneProjectDepth = 5, 5, 15
		}
		return kind
	}
	for n := range 10 {
		title := fmt.Sprintf("Meridian gauge %d", n+1)
		embedder.vectors[issueEmbeddingText(title, "")] = walkTwinDecoy(0.6+float64(n)/1000, 2+n, 1500+n)
		createSearchIssue(t, handler, project, title, "")
	}
	const title = "Sextant calibration record"
	embedder.vectors[issueEmbeddingText(title, "")] = angledVector(0.8, 40)
	nearest := createSearchIssue(t, handler, project, title, "")
	awaitBackgroundWrites(t, served)
	windowOwedOwners(t, served.deps)
	processAllPending(t, database, embedder)
	buildWalkTwinGraphs(t, database, project)

	response := wantStatus(t, "the related-item check of HOME", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/HOME/related", map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK)
	offered := decodeBody[displaymodel.Suggestions](t, response)
	if !slices.ContainsFunc(offered.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Errorf("the related-item check of HOME offered %v without %s, the nearest issue by its full vector, which its walk reaches only at the one-project depth (search %s)",
			offered.Related, nearest, offered.Search)
	}

	exactOptions := testServerOptions{store: database, embedder: embedder, meaningVectors: NewMeaningVectorResidency(), meaningVectorExactWindows: 1 << 30}
	exact, _, _, _ := newRegisteredTestServer(t, exactOptions)
	reference := decodeBody[displaymodel.Suggestions](t, wantStatus(t, "the exact related-item check of HOME",
		dispatchRequest(t, exact, http.MethodPost, "/api/v1/projects/HOME/related",
			map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, "alice"), http.StatusOK))
	if !slices.ContainsFunc(reference.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == nearest }) {
		t.Fatalf("the exact related-item check offered %v without its nearest issue %s", reference.Related, nearest)
	}
}

func relatedQueueOptions(embedder embed.Embedder) testServerOptions {
	return testServerOptions{embedder: embedder, meaningVectors: NewMeaningVectorResidency(), clock: clocktest.Held()}
}

func failTheReachRead(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "make the reach unavailable", `alter table public.meaning_vectors_residency rename to unavailable_residency`)
}

// loseTheFillRecord takes the record of the vector fill away from a server that has read it, and
// answers what brings it back.
func loseTheFillRecord(t *testing.T, database *store.Store, served *server) (restore func()) {
	t.Helper()
	forget := func() {
		served.meaningVectorsFill.last.Store(int32(fillNotDone))
		served.meaningVectorsFill.rereadAt.Store(0)
	}
	seedExec(t, database, "take the fill's record away", `alter table public.meaning_vectors_fill rename to meaning_vectors_fill_away`)
	forget()
	return func() {
		t.Helper()
		seedExec(t, database, "bring the fill's record back", `alter table public.meaning_vectors_fill_away rename to meaning_vectors_fill`)
		forget()
	}
}

// A related-item check whose meaning queue left slices out answers by keywords and says that meaning
// search failed, since its contract has no word for a part of the meaning half. So does one that
// cannot read whether the vector fill is done, which must not read the graphs of every project
// instead. The same check with the queue whole says meaning and keywords, the control.
func TestARelatedCheckWhoseMeaningQueueLeftSlicesOutAnswersByKeywords(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, relatedQueueOptions(&fakeEmbedder{}))
	createSuggestionProject(t, handler, "HOME")
	key := createSearchIssue(t, handler, "HOME", "Zeppelin hangar planning", "")
	check := func(what string) displaymodel.Suggestions {
		t.Helper()
		return decodeBody[displaymodel.Suggestions](t, wantStatus(t, what, dispatchRequest(t, handler, http.MethodPost,
			"/api/v1/projects/HOME/related", map[string]any{"title": "Zeppelin hangar"}, "alice"), http.StatusOK))
	}
	if whole := check("control: the check with its queue whole"); whole.Search != relatedMeaningAndKeywords || whole.SearchNote != "" {
		t.Fatalf("control: the check with its queue whole says %q, %q, want %q and no note", whole.Search, whole.SearchNote, relatedMeaningAndKeywords)
	}
	byKeywords := func(what string) {
		t.Helper()
		partial := check(what)
		if note := relatedKeywordsOnlyNote(relatedReasonMeaningFailed, ""); partial.Search != relatedKeywordsOnly || partial.SearchNote != note {
			t.Errorf("%s says %q, %q, want %q, %q", what, partial.Search, partial.SearchNote, relatedKeywordsOnly, note)
		}
		if !slices.ContainsFunc(partial.Related, func(item displaymodel.WriteSuggestion) bool { return item.Owner.Key == key }) {
			t.Errorf("%s offers %+v, want %s", what, partial.Related, key)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	byKeywords("the check that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	byKeywords("the check whose queue left slices out")
}

// A cross-project leg whose meaning queue left slices out fails, so the check drops it as a failed
// read, as crossProjectDropReason names it, and so does one that cannot read whether the vector fill
// is done. The same leg with the queue whole offers the other
// project's answered question, the control.
func TestACrossProjectLegWhoseMeaningQueueLeftSlicesOutFails(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	handler, database, _, served := newRegisteredTestServer(t, relatedQueueOptions(embedder))
	createSuggestionProject(t, handler, "HOME")
	createSuggestionProject(t, handler, "OTHER")
	owner := createSearchIssue(t, handler, "OTHER", "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)
	ctx := withHeldViewer(t.Context(), everyProjectViewer)
	leg := func() ([]displaymodel.SearchResult, error) {
		return served.relatedOtherProjects(ctx, queryVector(), "HOME", embedder.Identity(), everyProjectViewer, nil)
	}
	if whole, err := leg(); err != nil || !slices.ContainsFunc(whole, func(result displaymodel.SearchResult) bool { return result.ID == offered }) {
		t.Fatalf("control: the leg with its queue whole answers %+v, %v, want the answered question %s", whole, err, offered)
	}
	fails := func(what string) {
		t.Helper()
		if partial, err := leg(); err == nil || crossProjectDropReason(ctx, err) != crossProjectReadFailed {
			t.Errorf("%s answers %d questions and the error %v, want a failed read", what, len(partial), err)
		}
	}
	restore := loseTheFillRecord(t, database, served)
	fails("the leg that cannot read the fill's record")
	restore()
	failTheReachRead(t, database)
	fails("the leg whose meaning queue left slices out")
}
