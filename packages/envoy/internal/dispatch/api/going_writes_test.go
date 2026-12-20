package api_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// composedWritesAtV1 is "<method> <pattern>" of each write the composed server serves at /api/v1,
// with the routes the composition composed.
func composedWritesAtV1(t *testing.T) ([]string, []api.Route) {
	t.Helper()
	server := apptest.New(t, apptest.WithoutTestHooks())
	routes := make([]api.Route, len(server.Composed))
	var writes []string
	for index, route := range server.Composed {
		routes[index] = route.Route
		if route.Method() != http.MethodGet && strings.HasPrefix(route.Pattern(), "/api/v1/") {
			writes = append(writes, route.Key())
		}
	}
	slices.Sort(writes)
	return writes, routes
}

// TestEveryGoingWriteIsBoundOrExcluded holds the going catalogue's /api/v1 table to the writes of
// the composed server, every module's: each write is bound by a tool row, by the route its
// declaration answered, or is named among the writes no tool performs; no tool row names a route
// the server does not serve; and no row binds a tool the catalogue leaves out on purpose, whose
// exclusion stands.
func TestEveryGoingWriteIsBoundOrExcluded(t *testing.T) {
	t.Parallel()
	writes, routes := composedWritesAtV1(t)
	bound, unresolved := api.GoingBoundWrites(routes, 1)
	for _, tool := range unresolved {
		t.Errorf("%s binds a row to a route the composed server does not serve at /api/v1", tool)
	}
	leftOut := api.GoingToolsLeftOut()
	for _, route := range slices.Sorted(maps.Keys(bound)) {
		for _, tool := range bound[route] {
			if slices.Contains(leftOut, tool) {
				t.Errorf("%s binds %s, and the catalogue leaves the tool out", tool, route)
			}
		}
	}
	for _, write := range writes {
		if _, isBound := bound[write]; !isBound && !slices.Contains(api.GoingMutatingRoutesWithNoTool(), write) {
			t.Errorf("%s is a write no tool row binds and no exclusion names", write)
		}
	}
}

// TestTheMutatingRoutesNoToolSpecNames: the catalogue's gap, named rather than refused. A write
// of the composed server no catalogue action performs is an operation the bar cannot yet propose,
// or, for the writes of the tools the catalogue leaves out and the document header's review
// route, one it must never propose, and the list is committed so a write added later is either
// given a tool or added to it.
func TestTheMutatingRoutesNoToolSpecNames(t *testing.T) {
	t.Parallel()
	writes, routes := composedWritesAtV1(t)
	bound, _ := api.GoingBoundWrites(routes, 1)
	var gap []string
	for _, write := range writes {
		if _, isBound := bound[write]; !isBound {
			gap = append(gap, write)
		}
	}
	t.Logf("%d writes of the composed server no dispatch tool performs:\n%s", len(gap), strings.Join(gap, "\n"))
	if !slices.Equal(gap, api.GoingMutatingRoutesWithNoTool()) {
		t.Fatalf("the writes no tool performs are:\n%s\n\nupdate goingMutatingRoutesWithNoTool, or give the new write a tool in goingToolRoutes", strings.Join(gap, "\n"))
	}
}
