package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	// Ten prefix-near decoys put the full-vector winner beyond five rows but within fifteen.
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
	recordEmbeddingProjectKeyFill(t, database, true)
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
