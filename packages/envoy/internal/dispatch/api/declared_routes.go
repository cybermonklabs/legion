package api

import (
	"cmp"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type MountedRoute struct {
	Method  string
	Pattern string
}

func (route MountedRoute) TestHook() bool {
	return testHookMounts()[route]
}

var testHookMounts = sync.OnceValue(func() map[MountedRoute]bool {
	served := &server{Server: &core.Server{Deps: core.Deps{TestHooksEnabled: true}}}
	out := map[MountedRoute]bool{}
	for _, declaration := range served.Registries().SortedDeclarations() {
		if !declaration.Decl.TestHook {
			continue
		}
		for _, route := range testHookRoutes(served, declaration.Decl) {
			out[MountedRoute{Method: route.Method, Pattern: route.Pattern}] = true
		}
	}
	return out
})

func DeclaredRoutes() []MountedRoute {
	var out []MountedRoute
	for _, route := range (&server{Server: &core.Server{Deps: core.Deps{TestHooksEnabled: true}}}).routes() {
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
