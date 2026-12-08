//go:build !testhooks

package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/logtest"
)

// patternMux is a RouteMux that keeps each pattern a server mounts on it and serves nothing.
type patternMux struct{ patterns []string }

func (m *patternMux) Handle(pattern string, _ http.Handler) {
	m.patterns = append(m.patterns, pattern)
}

func (m *patternMux) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
}

// The production build, the one with no testhooks tag, holds no test hook: no route file of the
// build declares one (routeDecl.TestHook), no route of the table is a hook's path, and no pattern
// a registered server mounts on its mux is either. A hook's path holds /_test, at /api/v1 and at
// /api/v2/_test alike (testHookV2Pattern), so a path that holds it is a hook's.
func TestTheProductionTableMountsNoHook(t *testing.T) {
	t.Parallel()
	for _, declaration := range routeRegistry {
		if declaration.TestHook || strings.Contains(declaration.Pattern, "/_test") {
			t.Errorf("the production build declares the test hook %s %s", declaration.Method, declaration.Pattern)
		}
	}
	routes := (&server{}).routes()
	if len(routes) == 0 {
		t.Fatal("the table holds no route, so this walk read nothing")
	}
	for _, route := range routes {
		if strings.Contains(route.Pattern, "/_test") {
			t.Errorf("the table mounts the hook path %s %s", route.Method, route.Pattern)
		}
	}
	mux := &patternMux{}
	Register(mux, t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")})
	if len(mux.patterns) < len(routes) {
		t.Fatalf("Register mounted %d patterns and the table holds %d routes", len(mux.patterns), len(routes))
	}
	for _, pattern := range mux.patterns {
		if strings.Contains(pattern, "/_test") {
			t.Errorf("Register mounted the hook path %s", pattern)
		}
	}
}

// A past-time answer that names a member asof.AbsentFields does not hold for its route is a
// programming error (misnamedAbsent). The production build logs it and refuses the answer 500
// with none of the handler's body, and does not panic: only the testhooks build panics on it
// (misnamedAbsentPanics), so every test binary stops on the bug.
func TestAMisnamedAbsentRowLogsInTheProductionBuild(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	const route = "GET /api/v1/issues/{key}"
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	response := httptest.NewRecorder()
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				t.Fatalf("the answer panicked with %v, want it logged and refused 500", panicked)
			}
		}()
		serveAtCut(response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), route, cut, accesslog.CutFromAsOf,
			func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/title")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"title":"the title as it stands now"}`))
			})
	}()
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "as it stands now") {
		t.Errorf("the answer is %d %q, want 500 with none of the handler's body", response.Code, response.Body.String())
	}
	var logged []slog.Record
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, "a past-time answer names what it may not leave out") {
			logged = append(logged, record)
		}
	}
	if len(logged) != 1 || logged[0].Level != slog.LevelError {
		t.Fatalf("logged %d records of the misnamed member (%+v), want one at ERROR", len(logged), logged)
	}
	attributes := map[string]string{}
	logged[0].Attrs(func(attribute slog.Attr) bool {
		attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	if attributes["route"] != route || !strings.Contains(attributes["problem"], "/title") {
		t.Errorf("the record names route %q and problem %q, want %q and a problem naming /title",
			attributes["route"], attributes["problem"], route)
	}
}
