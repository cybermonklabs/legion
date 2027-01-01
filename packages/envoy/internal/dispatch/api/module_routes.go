package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	for _, route := range served.tableRoutes() {
		if route.Ref.Module == module {
			routes = append(routes, core.Route{Route: route, ModuleForAPI: module, Defaults: defaults})
		}
	}
	return routes
}

// OperationRoutes is the operation of binding as a route at each version it is served at. Its
// layers read the binding's hooks.
func OperationRoutes(binding routing.Binding) []core.Route {
	var routes []core.Route
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		if route, served := operationRoute(binding, version); served {
			routes = append(routes, core.Route{Route: route, ModuleForAPI: binding.Facts().Module, Binding: &binding})
		}
	}
	return routes
}

// TestRow is the operation of binding as a row of package api's table, for a test that compares the
// two forms: the server mounts it with its rows, behind the layers of a row, and handler writes the
// answer that Huma writes for the operation. A module serves it among its app.Built.Rows.
func TestRow(binding routing.Binding, handler http.HandlerFunc) []core.Route {
	routes := OperationRoutes(binding)
	for index := range routes {
		routes[index].Route.Handler = handler
	}
	return routes
}

func operationRoute(binding routing.Binding, version core.ApiVersion) (core.ApiRoute, bool) {
	facts := binding.Facts()
	route, served := humaserve.RouteAt(facts, version)
	route.Ref, route.Hooks = core.OperationRouteRef(facts), binding.Hooks()
	return route, served
}

func composedOperations(composed []core.Route) []core.ApiRoute {
	var operations []core.ApiRoute
	for _, route := range composed {
		if route.Binding == nil {
			continue
		}
		operation, _ := operationRoute(*route.Binding, route.Route.Version)
		operation.Handler = route.Route.Handler
		operations = append(operations, operation)
	}
	return operations
}

// StampRoutes gives each route of routes, everything a server serves, what the others decide for it: a
// /api/v1 route stores nothing where its /api/v2 successor, which can be a module's operation, is a
// computation. It answers each grant to a limited token that the token's gate cannot enforce, and each
// policy field that a module's defaults state and may not.
func StampRoutes(routes []core.Route) []string {
	stamped := composedRoutes(routes, nil)
	faults := slices.Concat(operationDefaultRefusals(routes), stampRoutes(stamped))
	for index := range routes {
		routes[index].Route = stamped[index]
	}
	return faults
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

func composedRows(composed []core.Route, table []core.ApiRoute) (rows []core.ApiRoute, leftOut []string) {
	if composed == nil {
		return table, nil
	}
	built := make(map[string]core.ApiRoute, len(table))
	for _, route := range table {
		built[route.Method+" "+route.Pattern] = route
	}
	for _, route := range composed {
		name := route.Method() + " " + route.Pattern()
		if row, held := built[name]; held {
			rows = append(rows, row)
			delete(built, name)
		}
	}
	return rows, slices.Sorted(maps.Keys(built))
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
