package api

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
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

// DryRunRoutes is each declared route whose query takes dry_run, so that a request can only try what
// the route does.
func DryRunRoutes() []MountedRoute {
	var out []MountedRoute
	for _, route := range (&server{Server: &core.Server{Deps: everyRouteDeps()}}).routes() {
		if query, err := core.CompileV2Query(route.Query); err == nil {
			if _, takes := query.Field("dry_run"); takes {
				out = append(out, MountedRoute{Method: route.Method, Pattern: route.Pattern})
			}
		}
	}
	return out
}
