package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// The two answers the case reads back. Each holds markdown the tree says something about, so a
// tree answered for one of them cannot be the other's and cannot be the plain text either.
const (
	relatedTreesOwnAnswer   = "We drop the **rendered page** cache first, and keep the index cache."
	relatedTreesOtherAnswer = "Empty the *page store* first; the index store costs more to rebuild."
)

// relatedTreesRequest is the POST form of the related route, which runs both legs of the check:
// as the dashboard's related panel reads it when trees is true (`Dispatch-Trees: 1`), and as
// `dispatch related` reads it, with no header at all, when it is false.
func relatedTreesRequest(t *testing.T, handler http.Handler, project string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"title": crossProjectQuestion})
	if err != nil {
		t.Fatalf("encode the related request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+project+"/related", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST the related route of %s with trees=%t: status=%d body=%s",
			project, trees, response.Code, response.Body.String())
	}
	return response
}

func requireRelatedAsk(t *testing.T, items []model.WriteSuggestion, id string) {
	t.Helper()
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if item.Kind != "ask" || item.Ask == nil || item.Ask.State != "answered" ||
			!bytes.HasSuffix([]byte(item.Href), []byte("/asks/"+id)) || item.Snippet != "" {
			t.Errorf("related ask %s: want answered state and its original link without a snippet", id)
		}
		return
	}
	t.Errorf("related check did not offer ask %s among %v", id, relatedItemIDs(items))
}

// relatedTreesFixture seeds the two projects the case checks across: one answered question of the
// asking project, which the one-project leg finds, and one of another project, which the
// cross-project leg finds. Each is the nearest thing its project holds to the question, and
// neither shares a word with it, so the check can reach them by meaning alone.
//
// It answers the handler, the ask of the asking project and the ask of the other one.
func relatedTreesFixture(t *testing.T, asking, other string) (http.Handler, string, string) {
	t.Helper()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	var handler http.Handler
	var database *store.Store
	handler, database, _ = newTestServer(t, testServerOptions{embedder: embedder, relatedBound: meaningVerdictBound(t)})

	createSuggestionProject(t, handler, asking)
	host := createSearchIssue(t, handler, asking, "Our own settled questions", "Questions this project settled itself.")
	own := seedAnsweredQuestion(t, handler, database, embedder, host,
		"Which cache does this project drop first when the backlog grows?", relatedTreesOwnAnswer, 0.95, 10)

	createSuggestionProject(t, handler, other)
	owner := createSearchIssue(t, handler, other, "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?", relatedTreesOtherAnswer, 0.9, 2)

	refreshTermStats(t, database, asking)
	processAllPending(t, database, embedder)
	return handler, own, offered
}

func TestRelatedRouteShowsAskStateAndLinkWithoutTheAnswer(t *testing.T) {
	t.Parallel()
	handler, own, offered := relatedTreesFixture(t, "XTRE", "XTRO")
	requireAnsweredTree(t, treesRequest(t, handler, "/api/v1/asks/"+own, true), "ask.answer.text_tree", relatedTreesOwnAnswer)
	requireAnsweredTree(t, treesRequest(t, handler, "/api/v1/asks/"+offered, true), "ask.answer.text_tree", relatedTreesOtherAnswer)

	for _, trees := range []bool{false, true} {
		response := relatedTreesRequest(t, handler, "XTRE", trees)
		suggestions := decodeBody[*model.Suggestions](t, response)
		if suggestions.Search != relatedMeaningAndKeywords {
			t.Fatalf("trees=%t: want meaning and keywords to run both legs, got %s", trees, suggestions.Search)
		}
		if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
			t.Errorf("trees=%t: offered %v of the other project, want %s", trees, ids, offered)
		}
		requireRelatedAsk(t, suggestions.Related, own)
		for _, item := range suggestions.OtherProjects {
			if item.Kind != "ask" || !bytes.HasSuffix([]byte(item.Href), []byte("/asks/"+offered)) || item.Snippet != "" {
				t.Errorf("trees=%t: want offered ask %s with its original link and no snippet", trees, offered)
			}
		}
		for _, field := range []string{`"answer":`, `"resolution":`, `"text_tree":`, relatedTreesOwnAnswer, relatedTreesOtherAnswer} {
			if bytes.Contains(response.Body.Bytes(), []byte(field)) {
				t.Errorf("trees=%t: related response contains answer content", trees)
			}
		}
	}
}
