//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SearchRequestOn(t *testing.T, handler http.Handler, path, query string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, path+"?"+query, nil, "alice")
}

func SearchRequest(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	return SearchRequestOn(t, handler, "/api/v1/search", query)
}

func SearchResponseOn(t *testing.T, handler http.Handler, path, query string) displaymodel.SearchResponse {
	t.Helper()
	response := SearchRequestOn(t, handler, path, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s: status=%d body=%s", path, query, response.Code, response.Body.String())
	}
	return DecodeBody[displaymodel.SearchResponse](t, response)
}

func SearchResponse(t *testing.T, handler http.Handler, query string) displaymodel.SearchResponse {
	t.Helper()
	return SearchResponseOn(t, handler, "/api/v1/search", query)
}

func SearchResultOf(body displaymodel.SearchResponse, kind, id string) *displaymodel.SearchResult {
	for index := range body.Results {
		if body.Results[index].Kind == kind && body.Results[index].ID == id {
			return &body.Results[index]
		}
	}
	return nil
}

func CreateSearchIssue(t testing.TB, handler http.Handler, project, title, spec string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response).Key
}

func SearchWordsListed(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	var listed bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_word_projects where project_key = $1 and listed)`, project).Scan(&listed); err != nil {
		t.Fatalf("read whether %s is on the word counts' list: %v", project, err)
	}
	return listed
}

func SearchCoverageResponse(t *testing.T, handler http.Handler) model.SearchCoverage {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/search/coverage", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search coverage: status=%d body=%s", response.Code, response.Body.String())
	}
	report := DecodeBody[model.SearchCoverage](t, response)
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("encode search coverage: %v", err)
	}
	if body := bytes.TrimSuffix(response.Body.Bytes(), []byte("\n")); !bytes.Equal(body, encoded) {
		t.Fatalf("search coverage body is not model.SearchCoverage's encoding:\nbody  %s\nmodel %s", body, encoded)
	}
	return report
}
