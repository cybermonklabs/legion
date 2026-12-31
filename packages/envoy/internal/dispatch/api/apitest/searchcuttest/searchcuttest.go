//go:build testhooks

// Package searchcuttest holds the search-at-a-cut world that the api search tests share: a test server
// with one issue, the writes those tests make, and the searches they make at a cut and now. The world is
// here, and not in a test package, so that the search tests can live in more than one package.
package searchcuttest

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const Query = "wibbleflorp"

type World struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Embedder *apitest.FakeEmbedder
	Issue    string
	Spec     string
}

func NewWorld(t *testing.T, project, title, spec string) *World {
	t.Helper()
	return NewWorldWith(t, testserver.TestServerOptions{}, project, title, spec)
}

func NewWorldWith(t *testing.T, options testserver.TestServerOptions, project, title, spec string) *World {
	t.Helper()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{Query: apitest.QueryVector()}}
	options.Embedder = embedder
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	issue := apitest.CreateInteractionIssue(t, handler, project, title, spec)
	return &World{Handler: handler, Database: database, Served: served, Embedder: embedder, Issue: issue.Key, Spec: issue.PrimaryArtifactID}
}

func (w *World) Settle(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, w.Served)
	testserver.SafeHorizon(t, w.Served)
}

func (w *World) Cut(t *testing.T) asof.Cut {
	t.Helper()
	w.Settle(t)
	return apitest.DatabaseCut(t, w.Database)
}

func (w *World) Fill(t *testing.T, cut asof.Cut) {
	t.Helper()
	w.Settle(t)
	apitest.FillTextVersionsPast(t, w.Database, cut)
}

func (w *World) Comment(t *testing.T, body string) string {
	t.Helper()
	return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.Issue+"/comments",
		map[string]any{"body": body}, "alice")).ID
}

func (w *World) Message(t *testing.T, body string) string {
	t.Helper()
	return apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.Issue+"/messages",
		map[string]any{"body": body}, "alice")).ID
}

func (w *World) Edit(t *testing.T, path, body string) {
	t.Helper()
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, path, map[string]any{"body": body}, "alice")
}

func (w *World) EmbedPost(t *testing.T, kind, id string, vector []float32) {
	t.Helper()
	apitest.EmbedWindowsAs(t, w.Database, w.Embedder, kind+"_block", kind+"/"+id, vector)
}

type Answer struct {
	displaymodel.SearchResponse
	Raw    map[string]any
	Absent []string
}

func (a Answer) Hit(kind, id string) *displaymodel.SearchResult {
	for index := range a.Results {
		if a.Results[index].Kind == kind && a.Results[index].ID == id {
			return &a.Results[index]
		}
	}
	return nil
}

func (w *World) SearchAt(t *testing.T, query url.Values, cut asof.Cut) Answer {
	t.Helper()
	return w.SearchAtAs(t, query, cut, "alice")
}

func (w *World) SearchAtAs(t *testing.T, query url.Values, cut asof.Cut, login string) Answer {
	t.Helper()
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
	response := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	answer := Answer{SearchResponse: apitest.DecodeBody[displaymodel.SearchResponse](t, response),
		Absent: apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))}
	if err := json.Unmarshal(response.Body.Bytes(), &answer.Raw); err != nil {
		t.Fatalf("GET %s: decode the answer: %v", target, err)
	}
	return answer
}

func (w *World) SearchNow(t *testing.T, query url.Values) displaymodel.SearchResponse {
	t.Helper()
	return apitest.SearchResponseOn(t, w.Handler, "/api/v1/search/results", query.Encode())
}

// AskLacks names what the page's hit of the ask id holds no value for, of its link and its text.
func (a Answer) AskLacks(t *testing.T, id string) []string {
	t.Helper()
	at := slices.IndexFunc(a.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "ask" && result.ID == id })
	if at < 0 {
		t.Fatalf("the page %+v holds no ask %s", a.Results, id)
	}
	results, _ := a.Raw["results"].([]any)
	hit, _ := results[at].(map[string]any)
	var lacks []string
	for _, member := range []string{"href", "snippet"} {
		if _, given := hit[member]; !given {
			lacks = append(lacks, member)
		}
	}
	return lacks
}
