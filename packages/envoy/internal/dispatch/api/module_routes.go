package api

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

// Bindings is the routes module api serves on a server built with deps: its rows at each version
// they are served at and, with Deps.TestHooks on, its test hooks.
func Bindings(deps core.Deps) []core.Route {
	return registryRoutes(deps, core.PackageRegistries(), core.ModuleAPI)
}

// V1LegacyBindings is the routes module v1legacy serves: the frozen /api/v1 route files.
func V1LegacyBindings(deps core.Deps) []core.Route {
	return registryRoutes(deps, core.PackageRegistries(), core.ModuleV1Legacy)
}

func registryRoutes(deps core.Deps, registries core.RouteRegistries, module string) []core.Route {
	served := &server{Server: &core.Server{Deps: deps, ServerRouteState: core.ServerRouteState{RouteRegistries: registries}}}
	defaults := registries.Of(module).Defaults
	var routes []core.Route
	for _, route := range served.routes() {
		if route.Ref.Module == module {
			routes = append(routes, core.Route{Route: route, ModuleForAPI: module, Defaults: defaults})
		}
	}
	return routes
}

func composedRoutes(composed []core.Route, table []core.ApiRoute) []core.ApiRoute {
	if composed == nil {
		return table
	}
	routes := make([]core.ApiRoute, len(composed))
	for index, route := range composed {
		routes[index] = route.Route
	}
	return routes
}

// WriteRouteIndexOf writes the body the index of one version of the API answers over routes, the
// composed routes of a server without test hooks: version 1 is GET /api/v1's, version 2 GET
// /api/v2's, and any other is refused. `envoy-dispatch routes` prints it, and the docs site's API
// reference is generated from that output.
func WriteRouteIndexOf(w io.Writer, version int, routes []core.Route) error {
	composed := composedRoutes(routes, nil)
	switch core.ApiVersion(version) {
	case core.ApiV1:
		return json.NewEncoder(w).Encode(routeIndexBody(routeIndexEntries(requestkit.ServedAt(core.ApiV1, composed))))
	case core.ApiV2:
		return json.NewEncoder(w).Encode(requestkit.RouteIndexV2Body(requestkit.RouteIndexV2Entries(requestkit.ServedAt(core.ApiV2, composed)), core.PageQuery{}))
	}
	return fmt.Errorf("the API has no version %d: its versions are 1 and 2", version)
}
