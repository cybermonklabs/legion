package api

import (
	"cmp"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type MountedRoute struct {
	Method  string
	Pattern string
}

// DeclaredRoutes is the address of each of routes, the composed routes of a server, and of each route
// that Dispatch mounts beside them, once, in the patterns' order.
func DeclaredRoutes(routes []core.Route) []MountedRoute {
	return mountedRoutes(composedRoutes(routes, nil))
}

func rowsAlone(routes []core.ApiRoute) []core.ApiRoute {
	return slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return route.Ref.NamesOperation() })
}

func mountedRoutes(routes []core.ApiRoute) []MountedRoute {
	routes = rowsAlone(routes)
	var out []MountedRoute
	for _, route := range routes {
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

// DryRunRoutes is each of routes, the composed routes of a server, whose query takes dry_run, so that a
// request can only try what the route does.
func DryRunRoutes(routes []core.Route) []MountedRoute {
	var out []MountedRoute
	for _, route := range rowsAlone(composedRoutes(routes, nil)) {
		query, err := core.CompileV2Query(route.Query)
		if err != nil {
			query = routing.QueryKeys(reflect.TypeOf(route.Query))
		}
		if _, takes := query.Field("dry_run"); takes {
			out = append(out, MountedRoute{Method: route.Method, Pattern: route.Pattern})
		}
	}
	return out
}
