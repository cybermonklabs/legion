package api

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type MountedRoute struct {
	Method  string
	Pattern string
}

func DeclaredRoutes() []MountedRoute {
	var out []MountedRoute
	for _, route := range (&server{Server: &core.Server{Deps: everyRouteDeps()}}).routes() {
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
