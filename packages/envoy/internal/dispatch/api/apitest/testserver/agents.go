//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func AgentsHandler(t *testing.T, envoyURL string) http.Handler {
	t.Helper()
	return AgentsHandlerWithStore(t, envoyURL, storetest.Open(t))
}

func AgentsHandlerWithStore(t *testing.T, envoyURL string, database *store.Store) http.Handler {
	t.Helper()
	deps := core.Deps{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Envoy:       envoy.New(envoyURL),
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	return mux
}

func AnswerListRefilling(w http.ResponseWriter, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	core.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "envoy: the agent list is refilling; try again in a moment", "code": "refilling",
	})
}

func RequireEnvoyRefilling(t *testing.T, table []core.ApiRouteForTest, route string, response *httptest.ResponseRecorder, retryAfter string) {
	t.Helper()
	want := map[string]string{"code": "ENVOY_REFILLING", "error": "The agent list is refilling. Try again in a moment."}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET %s: status=%d body=%s, want 503 ENVOY_REFILLING", route, response.Code, response.Body.String())
	}
	path, _, _ := strings.Cut(route, "?")
	wantType := ""
	for _, declared := range table {
		if declared.Method == http.MethodGet && declared.Pattern == path {
			wantType = core.ApiRouteRefusalFormForTest(declared).ContentType()
			break
		}
	}
	if wantType == "" {
		t.Fatalf("GET %s has no declared route", route)
	}
	if got := response.Header().Get("Content-Type"); got != wantType {
		t.Fatalf("GET %s: answered under %q, want its declared form %s", route, got, wantType)
	}
	if wantType == apirefusal.ProblemContentType {
		problem := apitest.DecodeBody[dispatchwire.Problem](t, response)
		if problem.Type != dispatchwire.ProblemType(want["code"]) || problem.Title != http.StatusText(http.StatusServiceUnavailable) ||
			problem.Status != http.StatusServiceUnavailable || problem.Detail != want["error"] {
			t.Fatalf("GET %s: problem = %+v, want the 503 ENVOY_REFILLING problem", route, problem)
		}
		if code, text := RefusalOf(t, response); code != want["code"] || text != want["error"] {
			t.Fatalf("GET %s: refusal %s %q, want %s %q", route, code, text, want["code"], want["error"])
		}
	} else {
		if got := apitest.DecodeBody[map[string]string](t, response); !reflect.DeepEqual(got, want) {
			t.Fatalf("GET %s: body = %v, want %v", route, got, want)
		}
	}
	if got := response.Header().Get("Retry-After"); got != retryAfter {
		t.Fatalf("Retry-After = %q, want %q", got, retryAfter)
	}
}
