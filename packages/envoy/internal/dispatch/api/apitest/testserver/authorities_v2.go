//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func MountMadeUpRows(served *api.ServerForTest, runs *atomic.Int32, rows ...core.RouteRowForTest) http.Handler {
	mux := http.NewServeMux()
	for _, row := range rows {
		row.Handler = func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]int32{"run": runs.Add(1)})
		}
		for _, route := range requestkit.MountRowForTest(row) {
			LeaveV2RouteUndocumented(route.Method, route.Pattern, MadeUpReason)
			mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		}
	}
	return mux
}

func AssertScopeRefused(t *testing.T, what string, response *httptest.ResponseRecorder, scope string) {
	t.Helper()
	code, text := RefusalOf(t, response)
	if response.Code != http.StatusForbidden || code != "OAUTH_SCOPE_REQUIRED" || !strings.Contains(text, scope) ||
		response.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(scope) {
		t.Errorf("%s: answered %d %s (WWW-Authenticate %q), want 403 OAUTH_SCOPE_REQUIRED naming %s",
			what, response.Code, response.Body.String(), response.Header().Get("WWW-Authenticate"), scope)
	}
}

func AssertGateRefused(t *testing.T, what string, response *httptest.ResponseRecorder, scope, rule string) {
	t.Helper()
	AssertScopeRefused(t, what, response, scope)
	if _, text := RefusalOf(t, response); !strings.Contains(text, "which "+rule+" requires") {
		t.Errorf("%s: the refusal %q names no rule %q: the route's wrapper did not refuse it", what, text, rule)
	}
}
