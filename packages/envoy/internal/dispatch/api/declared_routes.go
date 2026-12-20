package api

import (
	"cmp"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MountedRoute is one (method, pattern) a Dispatch process mounts: the pattern the mount was
// registered under, which is the route its request line and its series name.
type MountedRoute struct {
	// Method is the method the mount takes, and "" for a mount that takes every method (the
	// GitHub proxy and the web app's files).
	Method  string
	Pattern string
}

// TestHook is whether the route is a test hook's mount, at its /api/v1 path or its /api/v2/_test
// path (testHookRoutes): a route its declaration marks routeDecl.TestHook, which only a server
// with Deps.TestHooksEnabled mounts and no deployment serves.
func (route MountedRoute) TestHook() bool {
	return testHookMounts()[route]
}

// testHookMounts are the mounts of every declaration marked TestHook.
var testHookMounts = sync.OnceValue(func() map[MountedRoute]bool {
	served := &server{deps: Deps{TestHooksEnabled: true}}
	out := map[MountedRoute]bool{}
	for _, declaration := range routeRegistry {
		if !declaration.TestHook {
			continue
		}
		for _, route := range testHookRoutes(served, declaration) {
			out[MountedRoute{Method: route.Method, Pattern: route.Pattern}] = true
		}
	}
	return out
})

// DeclaredRoutes is every (method, pattern) a Dispatch process mounts, sorted by pattern and then
// method, each once. The route table is read from what register mounts it from (routes()) with
// the test hooks, which register mounts under Deps.TestHooksEnabled: each route file's declaration
// and each /api/v2 row at every version it serves. The mounts beside the table - the two sockets,
// the router's sign-in routes, GitHub proxy and web app files, and the process's probes and
// metrics - are the routing declarations (routing.All) of the packages linked into the caller's
// binary, which in cmd/dispatch are every package that mounts one. A route added to the table or
// declared beside it is in this list with no edit here.
func DeclaredRoutes() []MountedRoute {
	var out []MountedRoute
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		out = append(out, MountedRoute{Method: route.Method, Pattern: route.Pattern})
	}
	for _, row := range routing.All() {
		out = append(out, MountedRoute{Method: row.Method, Pattern: row.Pattern})
	}
	slices.SortFunc(out, func(left, right MountedRoute) int {
		return cmp.Or(cmp.Compare(left.Pattern, right.Pattern), cmp.Compare(left.Method, right.Method))
	})
	return slices.Compact(out)
}
