//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

func probeRoute(t *testing.T, row core.RouteRowForTest, name string, handler http.HandlerFunc) (string, http.Handler) {
	t.Helper()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	row.Versions, row.Pattern, row.Handler = routing.OnlyV2, "/probe-"+name, handler
	routes := requestkit.MountRowForTest(row)
	if len(routes) != 1 {
		t.Fatalf("a row served at /api/v2 alone is mounted %d times", len(routes))
	}
	mux.HandleFunc(routes[0].Method+" "+routes[0].Pattern, api.ServerRouteHandlerForTest(served, routes[0]))
	return routes[0].Method + " " + routes[0].Pattern, mux
}

func writesCode(code apicode.Code) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		core.WriteErrorForTest(w, r, code, "the probe's refusal")
	}
}

// A handler of a row, one marked Undecoded included, that writes a code its row does not
// declare is a violation, reported with the route, the scope it wrote in and the code; and so is
// one that writes a code only a layer writes, or one the document publishes that its row's columns
// do not derive. A layer's write outside what the document names for its row is a violation too,
// and a declared code, the server's own fault, the missing store's DATABASE_UNAVAILABLE and the
// shutdown's SHUTTING_DOWN, from a handler or a layer, are none. The writer answers a violation as
// it would have answered it.
func TestAV2HandlerWritingAnUndeclaredCodeFails(t *testing.T) {
	t.Parallel()

	declaring := func(undecoded bool) core.RouteRowForTest {
		row := testserver.MadeUpRow()
		row.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
		row.Undecoded = undecoded
		return row
	}
	violation := func(name string, scope apirefusal.Scope, code apicode.Code) apirefusal.Violation {
		return apirefusal.Violation{Route: "GET /api/v2/probe-" + name, Scope: scope, Code: code, Detail: "the code is not declared by its route"}
	}

	t.Run("a handler's write", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name      string
			undecoded bool
			wrote     apicode.Code
			status    int
			violate   bool
		}{
			{"a code the row lacks", false, apicode.NotFound, http.StatusNotFound, true},
			{"a code only a layer writes", false, apicode.InvalidQuery, http.StatusBadRequest, true},
			{"a code the document publishes and the columns do not derive", false, apicode.ResultsOnlyToken, http.StatusForbidden, true},
			{"an actor code on a row that names no writer", false, apicode.ActorSessionMismatch, http.StatusForbidden, true},
			{"the missing store", false, apicode.DatabaseUnavailable, http.StatusServiceUnavailable, false},
			{"the shutdown", false, apicode.ShuttingDown, http.StatusServiceUnavailable, false},
			{"a declared code", false, apicode.IssueNotFound, http.StatusNotFound, false},
			{"the server's own fault", false, apicode.InternalError, http.StatusInternalServerError, false},
			{"a document tree of the server's own outside the schema", false, apicode.DocSchemaInternal, http.StatusInternalServerError, false},
			{"a caller's refusal", false, apicode.Unauthorized, http.StatusUnauthorized, false},
			{"a code an undecoded row lacks", true, apicode.NotFound, http.StatusNotFound, true},
			{"a code only a layer writes on an undecoded row", true, apicode.InvalidQuery, http.StatusBadRequest, true},
			{"a declared code on an undecoded row", true, apicode.IssueNotFound, http.StatusNotFound, false},
			{"a document tree of the server's own outside the schema, on an undecoded row", true, apicode.DocSchemaInternal, http.StatusInternalServerError, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				name := strings.NewReplacer(" ", "-", "'", "", ",", "").Replace(row.name)
				route, mux := probeRoute(t, declaring(row.undecoded), name, writesCode(row.wrote))
				response := apitest.TokenRequest(t, mux, http.MethodGet, "/api/v2/probe-"+name, nil, "agent-token", "")
				testserver.TakeHeldV2RefusalsOf(http.MethodGet, "/api/v2/probe-"+name)
				if response.Code != row.status {
					t.Errorf("the probe answered %d %s, want its handler's own %d: a violation changes no answer", response.Code, response.Body.String(), row.status)
				}
				got := apitest.TakeRoutePolicyViolations(route)
				var want []apirefusal.Violation
				if row.violate {
					want = []apirefusal.Violation{violation(name, apirefusal.ScopeHandler, row.wrote)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the probe recorded %+v, want %+v", got, want)
				}
			})
		}
	})

	t.Run("a layer's write", func(t *testing.T) {
		t.Parallel()
		for _, layer := range []struct {
			name      string
			undecoded bool
			wrote     apicode.Code
			violate   bool
		}{
			{"a code outside what the document names", false, apicode.FileStoreUnavailable, true},
			{"a code the document names", false, apicode.QueryKeyUnknown, false},
			{"a code the row declares", false, apicode.IssueNotFound, false},
			{"a code the document leaves out on purpose", false, apicode.OriginRefused, false},
			{"the missing store", false, apicode.DatabaseUnavailable, false},
			{"the shutdown", false, apicode.ShuttingDown, false},
			{"a code outside what the document names for an undecoded row", true, apicode.FileStoreUnavailable, true},
			{"a code the document names for an undecoded row", true, apicode.AsOfNotServed, false},
			{"a code of the query decoder on an undecoded row, which has none", true, apicode.QueryKeyUnknown, true},
		} {
			t.Run(layer.name, func(t *testing.T) {
				t.Parallel()
				name := "layer-" + strings.NewReplacer(" ", "-", "'", "", ",", "").Replace(layer.name)
				row := declaring(layer.undecoded)
				row.Versions, row.Pattern = routing.OnlyV2, "/probe-"+name
				route := requestkit.MountRowForTest(row)[0]
				mux := http.NewServeMux()
				mux.HandleFunc(route.Method+" "+route.Pattern, api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, writesCode(layer.wrote)))
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/probe-"+name, nil))
				testserver.TakeHeldV2RefusalsOf(route.Method, route.Pattern)
				got := apitest.TakeRoutePolicyViolations(route.Method + " " + route.Pattern)
				var want []apirefusal.Violation
				if layer.violate {
					want = []apirefusal.Violation{violation(name, apirefusal.ScopeLayer, layer.wrote)}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the layer's write of %s recorded %+v (answered %d), want %+v", layer.wrote.Name(), got, response.Code, want)
				}
			})
		}
	})

	t.Run("a row's other mounts", func(t *testing.T) {
		t.Parallel()
		row := declaring(false)
		row.Pattern = "/probe-another-mount"
		for _, route := range requestkit.MountRowForTest(row) {
			if route.Version == core.ApiV1ForTest && api.RouteRefusalPolicyForTest(route) != nil {
				t.Errorf("%s carries a refusal policy", route.Pattern)
			}
		}
	})

	t.Run("each violation is listed with what finds its write", func(t *testing.T) {
		t.Parallel()
		violations := []apirefusal.Violation{
			{Route: "GET /api/v2/widgets", Scope: apirefusal.ScopeHandler, Code: apicode.NotFound, Detail: "the first reason"},
			{Route: "PUT /api/v2/widgets/{id}", Scope: apirefusal.ScopeLayer, Code: apicode.FileStoreUnavailable, Detail: "the second reason"},
		}
		got := apitest.FormatRoutePolicyViolations(violations)
		lines := strings.Split(got, "\n")
		for _, violation := range violations {
			var named []string
			for _, line := range lines {
				if strings.Contains(line, violation.Route) {
					named = append(named, line)
				}
			}
			if len(named) != 1 {
				t.Errorf("the listing names %s on %d lines, want one:\n%s", violation.Route, len(named), got)
				continue
			}
			for _, part := range []string{violation.Scope.String(), violation.Code.String(), violation.Detail} {
				if !strings.Contains(named[0], part) {
					t.Errorf("the listing's line of %s lacks %q: %q", violation.Route, part, named[0])
				}
			}
		}
	})
}
