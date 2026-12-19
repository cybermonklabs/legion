package api

import (
	"net/http"
	"slices"
	"testing"
)

// ScratchWalkCounts logs, for each route source a moved walk reads, how many routes the walk read
// at the base (package api's own table and registries) and how many it reads over the composed
// routes.
func ScratchWalkCounts(t *testing.T, servedRoutes, hookedRoutes []Route) {
	served, hooked := composedRoutes(servedRoutes, nil), composedRoutes(hookedRoutes, nil)
	plain := (&server{}).routes()
	withHooks := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	count := func(source string, before, after int) {
		t.Logf("WALKCOUNT %s: before %d, after %d", source, before, after)
	}
	gets := func(table []apiRoute) int {
		n := 0
		for _, route := range table {
			if route.Method == http.MethodGet {
				n++
			}
		}
		return n
	}
	v2Bound := func(table []apiRoute) int {
		n := 0
		for _, route := range table {
			if route.v2Bound() {
				n++
			}
		}
		return n
	}
	oldV1 := slices.DeleteFunc(slices.SortedFunc(slices.Values(packageRegistries().declarations()), byPatternThenMethod),
		func(route routeDecl) bool { return route.TestHook })
	count("routes, no test hooks ((&server{}).routes() / composed WithoutTestHooks)", len(plain), len(served))
	count("routes, test hooks in (readOnlyTable, TestHooksEnabled routes() / composed)", len(withHooks), len(hooked))
	count("GET routes, test hooks in", gets(withHooks), gets(hooked))
	count("/api/v1 routes, test hooks in (openAPIRoutes(apiV1))", len(servedAt(apiV1, withHooks)), len(servedAt(apiV1, hooked)))
	count("/api/v2 routes, no test hooks", len(servedAt(apiV2, plain)), len(servedAt(apiV2, served)))
	count("/api/v2 routes, test hooks in", len(servedAt(apiV2, withHooks)), len(servedAt(apiV2, hooked)))
	count("v2-bound routes (the tour's routes)", v2Bound(withHooks), len(v2BoundRoutes(hooked)))
	count("keyed routes (keyedRouteNames)", len(func() []apiRoute {
		var keyed []apiRoute
		for _, route := range withHooks {
			if keyedMethod(route) {
				keyed = append(keyed, route)
			}
		}
		return keyed
	}()), len(func() []apiRoute {
		var keyed []apiRoute
		for _, route := range hooked {
			if keyedMethod(route) {
				keyed = append(keyed, route)
			}
		}
		return keyed
	}()))
	count("route file declarations, test hooks' in (packageRegistries().declarations() / declarationsOf)", len(packageRegistries().declarations()), len(declarationsOf(hooked)))
	count("GET declarations (declaredReads)", len(declaredReads(packageRegistries().declarations())), len(declaredReads(declarationsOf(hooked))))
	count("v1 declarations (v1Declarations)", len(oldV1), len(v1Declarations(served)))
	count("route rows (routeRows / routeRowsOf)", len((&server{}).routeRows()), len(routeRowsOf(served)))
}
