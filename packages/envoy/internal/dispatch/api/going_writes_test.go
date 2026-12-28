package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func composedWritesAtV1(t *testing.T) (map[string]string, []Route) {
	t.Helper()
	_, routes := composedServer(t, false)
	writes := map[string]string{}
	for _, route := range routes {
		if route.Method() != http.MethodGet && strings.HasPrefix(route.Pattern(), "/api/v1/") {
			writes[route.Method()+" "+route.Pattern()] = route.route.GoingExempt
		}
	}
	return writes, routes
}

// goingBoundWrites is each tool whose /api/v1 rows of the going table bind a route of routes,
// sorted, by the "<method> <pattern>" of that route at /api/v1, and each tool whose row names no
// route of routes there. Every tool of a route shared by two is kept, so a check of the tools is
// the same whatever order the table's map gives them in.
func goingBoundWrites(routes []Route) (bound map[string][]string, unresolved []string) {
	served := map[RouteRef]apiRoute{}
	for _, route := range routes {
		if route.route.Version == apiV1 {
			served[route.route.ref] = route.route
		}
	}
	bound = map[string][]string{}
	for _, tool := range slices.Sorted(maps.Keys(goingToolRoutes)) {
		for _, row := range goingToolRoutes[tool] {
			route, held := served[row.Route]
			if !held {
				unresolved = append(unresolved, tool)
				continue
			}
			if name := route.Method + " " + route.Pattern; !slices.Contains(bound[name], tool) {
				bound[name] = append(bound[name], tool)
			}
		}
	}
	return bound, unresolved
}

// TestEveryGoingWriteIsBoundOrExcluded holds the going catalogue's /api/v1 table to the writes of
// the composed server, every module's: each write is bound by a tool row or states on its
// declaration why the catalogue leaves it out (GoingExempt), and never both; no tool row names a
// route the server does not serve; and no row binds a tool the catalogue leaves out on purpose,
// whose exclusion stands.
func TestEveryGoingWriteIsBoundOrExcluded(t *testing.T) {
	t.Parallel()
	writes, routes := composedWritesAtV1(t)
	bound, unresolved := goingBoundWrites(routes)
	for _, tool := range unresolved {
		t.Errorf("%s binds a row to a route the composed server does not serve at /api/v1", tool)
	}
	leftOut := map[string]bool{}
	for _, left := range goingToolsLeftOut {
		leftOut[left.Tool] = true
	}
	for _, route := range slices.Sorted(maps.Keys(bound)) {
		for _, tool := range bound[route] {
			if leftOut[tool] {
				t.Errorf("%s binds %s, and the catalogue leaves the tool out", tool, route)
			}
		}
	}
	for _, write := range slices.Sorted(maps.Keys(writes)) {
		tools, isBound := bound[write]
		switch exempt := writes[write]; {
		case !isBound && exempt == "":
			t.Errorf("%s is a write no tool row binds, and its declaration states no going exemption", write)
		case isBound && exempt != "":
			t.Errorf("%s is bound by %s, and its declaration states the going exemption %q", write, strings.Join(tools, ", "), exempt)
		}
	}
}
