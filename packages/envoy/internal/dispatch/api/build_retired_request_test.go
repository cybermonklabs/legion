package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pageRequest is method target with body as login's page of build sends it: its build in
// contracts.DispatchWebBuildHeader, none when build is empty, and key in Idempotency-Key where set.
func pageRequest(t *testing.T, handler http.Handler, method, target string, body any, login, build, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, login)
	if build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// requireBuildRetired requires response to be the one answer to a request of a retired page:
// 410 BUILD_RETIRED, which no cache may keep. A browser keeps a 410 that carries no Cache-Control
// as fresh for ever and answers the reloaded page's own request with it, so the reloaded page,
// whose build is the live one, would be refused too.
func requireBuildRetired(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusGone || body.Code != "BUILD_RETIRED" || body.Error == "" {
		t.Fatalf("%s answered %d %s, want 410 BUILD_RETIRED with its reason", what, response.Code, strings.TrimSpace(response.Body.String()))
	}
	if cache := response.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("%s answered its 410 with Cache-Control %q, want no-store", what, cache)
	}
}

// Once the fleet has served one build alone for buildRetiredAfter, a request of a page of another
// build - a read or a write - is answered 410 BUILD_RETIRED and runs nothing: a write refused so
// claims no Idempotency-Key, so the reloaded page's send under the same key is made. A request
// naming the live build, a value that names no entry chunk, or no build at all is served as before,
// and so is every page while the build it names is not retired.
func TestARequestOfARetiredPageIsAnsweredBuildRetired(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: "/assets/index-new.js"})
	oneSettledBuild(t, database)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: %d %s", response.Code, response.Body.String())
	}

	requireBuildRetired(t, pageRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice", "/assets/index-old.js", ""),
		"a read of a page of the retired build")
	requireBuildRetired(t, pageRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, "alice", "/assets/index-old.js", ""),
		"a /api/v2 read of a page of the retired build")
	issue := map[string]any{"project": "TEST", "title": "pressed on a retired page", "force": true}
	requireBuildRetired(t, pageRequest(t, handler, http.MethodPost, "/api/v1/issues", issue, "alice", "/assets/index-old.js", "retired-press"),
		"a keyed write of a page of the retired build")
	// A build whose registry row is gone (dashboard.Prune keeps the newest few) is older still.
	requireBuildRetired(t, pageRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice", "/assets/index-pruned.js", ""),
		"a read of a page of a build no row names")

	for _, row := range []struct{ name, build string }{
		{"the live build", "/assets/index-new.js"},
		{"no build", ""},
		{"a value that is no entry chunk", "dev"},
		{"an entry chunk longer than 256 bytes", "/assets/index-" + strings.Repeat("x", 256) + ".js"},
	} {
		if response := pageRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice", row.build, ""); response.Code != http.StatusOK {
			t.Fatalf("a read naming %s answered %d %s, want 200", row.name, response.Code, response.Body.String())
		}
	}
	if response := pageRequest(t, handler, http.MethodPost, "/api/v1/issues", issue, "alice", "/assets/index-new.js", "retired-press"); response.Code != http.StatusCreated {
		t.Fatalf("the reloaded page's send under the refused write's key answered %d %s, want 201: the refusal claimed the key",
			response.Code, response.Body.String())
	}
}

// A page of another build is served while its build is not retired: during a roll, when two
// builds are live, and within buildRetiredAfter of the fleet last serving another build.
func TestARequestOfAnotherBuildIsServedUntilItsBuildRetires(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		arrange func(t *testing.T, database *store.Store)
	}{
		{"two live builds", func(t *testing.T, database *store.Store) {
			oneSettledBuild(t, database)
			registerProcess(t, database, "build-old", 0)
		}},
		{"the earlier build's last process gone half the bound ago", func(t *testing.T, database *store.Store) {
			oneSettledBuild(t, database)
			served(t, database, "build-old", 3*buildRetiredAfter, buildRetiredAfter/2)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{dashboardEntry: "/assets/index-new.js"})
			row.arrange(t, database)
			if response := pageRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice", "/assets/index-old.js", ""); response.Code != http.StatusOK {
				t.Fatalf("a read of a page of build-old answered %d %s, want 200", response.Code, response.Body.String())
			}
		})
	}
}
