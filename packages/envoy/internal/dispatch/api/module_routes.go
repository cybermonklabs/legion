package api

import (
	"encoding/json"
	"fmt"
	"io"
)

// Route is one route a module of package api serves, as the composition of the modules reads it:
// the module whose registry declares it, its method and the pattern it is served at, its policy
// with the module's defaults, whether it has a handler, and the key a module's handler is bound
// to it by.
type Route struct {
	route    apiRoute
	module   string
	defaults Policy
}

// Module is the module whose registry declares the route.
func (r Route) Module() string { return r.module }

// Method is the route's HTTP method.
func (r Route) Method() string { return r.route.Method }

// Pattern is the whole pattern the route is served at.
func (r Route) Pattern() string { return r.route.Pattern }

// Ref is the reference of the declaration the route was mounted from.
func (r Route) Ref() RouteRef { return r.route.ref }

// Policy is the route's policy, each field its declaration leaves at its zero value taken from its
// module's defaults.
func (r Route) Policy() Policy { return r.route.policy().WithDefaults(r.defaults) }

// Handled reports whether the route has a handler: its own, or its recovery binding's.
func (r Route) Handled() bool { return r.route.handler() != nil }

// HandlerKey is the key that names the route's handler where a module serves it.
func (r Route) HandlerKey() HandlerKey { return r.route.handlerKey }

// Bindings is the routes module api serves on a server built with deps: its rows at each version
// they are served at and, with Deps.TestHooksEnabled, its test hooks.
func Bindings(deps Deps) []Route { return registryRoutes(deps, moduleAPI) }

// V1LegacyBindings is the routes module v1legacy serves: the frozen /api/v1 route files.
func V1LegacyBindings(deps Deps) []Route { return registryRoutes(deps, moduleV1Legacy) }

// registryRoutes is the routes of module's registry in the table a server built with deps mounts.
func registryRoutes(deps Deps, module string) []Route {
	served := &server{deps: deps}
	defaults := served.registries().of(module).defaults
	var routes []Route
	for _, route := range served.routes() {
		if route.ref.module == module {
			routes = append(routes, Route{route: route, module: module, defaults: defaults})
		}
	}
	return routes
}

// policy is the Policy the mounted route holds, with the results scope, the approve-only admission
// (ApproveOnly, ApproveApprovalAsks) as applyApprovePolicy stamped them and the delegation grant
// (Delegation, DelegationState) as applyDelegationPolicy stamped it. The approve list's states stay
// on the mounted route (ApproveStates): a declaration's ApproveState is its own entry of that list,
// which a mounted route does not hold.
func (route apiRoute) policy() Policy {
	policy := route.routeRow.policy()
	policy.ResultsScope = route.ResultsScope
	policy.ApproveOnly, policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	policy.Delegation, policy.DelegationState = route.Delegation, route.DelegationState
	return policy
}

// composedRoutes is the routes the composition composed, or table where nothing composed them.
func composedRoutes(composed []Route, table []apiRoute) []apiRoute {
	if composed == nil {
		return table
	}
	routes := make([]apiRoute, len(composed))
	for index, route := range composed {
		routes[index] = route.route
	}
	return routes
}

// WriteRouteIndexOf writes the body the index of one version of the API answers over routes, the
// composed routes of a server without test hooks: version 1 is GET /api/v1's, version 2 GET
// /api/v2's, and any other is refused. `envoy-dispatch routes` prints it, and the docs site's API
// reference is generated from that output.
func WriteRouteIndexOf(w io.Writer, version int, routes []Route) error {
	composed := composedRoutes(routes, nil)
	switch apiVersion(version) {
	case apiV1:
		return json.NewEncoder(w).Encode(routeIndexBody(routeIndexEntries(servedAt(apiV1, composed))))
	case apiV2:
		return json.NewEncoder(w).Encode(routeIndexV2Body(routeIndexV2Entries(servedAt(apiV2, composed)), pageQuery{}))
	}
	return fmt.Errorf("the API has no version %d: its versions are 1 and 2", version)
}
