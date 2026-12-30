package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

func TestTheAnswerersSearchSaysWhetherItWasIncomplete(t *testing.T) {
	t.Parallel()
	const refused = "lighthouse roster"
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{}, refused: refused}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	dropSearchIndex(t, database, searchBM25CountIndex)
	issue := createInteractionIssue(t, handler, "GAPS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.").Key
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	search := served.goingSearch(searchorigin.ForAnswerRun(asking), "GAPS", model.Actor{}, model.BrowserActor("alice"))

	if found, err := search(served.requestContext(t.Context()), "lighthouse"); err != nil || !found.Incomplete {
		t.Errorf("with %s missing, the answerer's search answers %+v, %v; want it incomplete", searchBM25CountIndex, found, err)
	}
	if _, err := database.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	found, err := search(served.requestContext(t.Context()), "lighthouse")
	if err != nil || found.Incomplete || !slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.ID == issue }) {
		t.Errorf("with every index built, the answerer's search answers %+v, %v; want %s, and a complete search", found, err, issue)
	}
	if found, err := search(served.requestContext(t.Context()), refused); err != nil || !found.Incomplete {
		t.Errorf("with no meaning half, the answerer's search answers %+v, %v; want it incomplete", found, err)
	}
}
