//go:build testhooks

package testserver

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// ComposedServer is DirectServer over the routes of the module list: its table holds each operation of a
// module with its handler, as it holds the rows of package api.
func ComposedServer(deps core.Deps) *api.ServerForTest {
	return app.UnmountedForTest(app.Modules(), deps, DirectServer)
}

var composedTable = sync.OnceValue(func() []core.ApiRouteForTest {
	return api.ServerRoutesForTest(ComposedServer(core.Deps{}))
})

// TableRoute is the route of name in the table of a server without test hooks, bound to no server.
func TableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range composedTable() {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table holds no route %s", name)
	return core.ApiRouteForTest{}
}
