package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Route is one route that a module serves, as the composition of the modules reads it: a row of
// package api's table, or a module's operation at one version of the API.
type Route struct {
	route    apiRoute
	module   string
	defaults Policy
	// binding is the binding of a module's operation, and nil for a row.
	binding *routing.Binding
}

// Module is the module that declares the route.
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

// Handled reports whether the route has a handler. An operation's is its binding's, since the
// operation runs only inside Huma, whose middleware runs the route's layers.
func (r Route) Handled() bool {
	if r.binding != nil {
		return r.binding.Handled()
	}
	return r.route.Handler != nil
}

// HandlerKey is the key that names the route's handler where a module serves it.
func (r Route) HandlerKey() HandlerKey { return r.route.handlerKey }

// Bindings is the routes module api serves on a server built with deps: its rows at each version
// they are served at and, with Deps.TestHooksEnabled, its test hooks.
func Bindings(deps Deps) []Route { return registryRoutes(deps, moduleAPI) }

// V1LegacyBindings is the routes module v1legacy serves: the frozen /api/v1 route files.
func V1LegacyBindings(deps Deps) []Route { return registryRoutes(deps, moduleV1Legacy) }

func registryRoutes(deps Deps, module string) []Route {
	served := &server{deps: deps}
	defaults := deps.routeRegistries().of(module).defaults
	var routes []Route
	for _, route := range served.tableRoutes() {
		if route.ref.module == module {
			routes = append(routes, Route{route: route, module: module, defaults: defaults})
		}
	}
	return routes
}

// OperationRoutes is the operation of binding as a route at each version it is served at. Its
// layers read the binding's hooks.
func OperationRoutes(binding routing.Binding) []Route {
	var routes []Route
	for _, version := range []apiVersion{apiV1, apiV2} {
		if route, served := operationRoute(binding, version); served {
			routes = append(routes, Route{route: route, module: binding.Facts().Module, binding: &binding})
		}
	}
	return routes
}

// TestRow is the operation of binding as a row of package api's table, for a test that compares the
// two forms: the server mounts it with its rows, behind the layers of a row, and handler writes the
// answer that Huma writes for the operation. A module serves it among its Built.Rows.
func TestRow(binding routing.Binding, handler http.HandlerFunc) []Route {
	routes := OperationRoutes(binding)
	for index := range routes {
		routes[index].route.Handler = handler
	}
	return routes
}

func operationRoute(binding routing.Binding, version apiVersion) (apiRoute, bool) {
	facts := binding.Facts()
	registered, served := facts.Registration(int(version))
	if !served {
		return apiRoute{}, false
	}
	facts.Huma = registered
	route := routeFromPolicy(facts)
	route.Description = registered.Description
	route.GoingExempt, route.DecisionBlockExempt = facts.GoingExempt, facts.DecisionBlockExempt
	route.ref = RouteRef{module: facts.Module, operation: facts.Ref}
	route.hooks = binding.Hooks()
	if version == apiV1 {
		next, _ := binding.Facts().Registration(int(apiV2))
		route.Successor = successor{Method: next.Method, Pattern: strings.TrimPrefix(next.Path, versionPrefix(apiV2))}
	}
	return route, true
}

// composedOperations is the operations of composed as their bindings state them, for a server to
// stamp with the rest of its routes. One has a handler of its own only where TestRow gave it one.
func composedOperations(composed []Route) []apiRoute {
	var operations []apiRoute
	for _, route := range composed {
		if route.binding == nil {
			continue
		}
		operation, _ := operationRoute(*route.binding, route.route.Version)
		operation.Handler = route.route.Handler
		operations = append(operations, operation)
	}
	return operations
}

// StampRoutes gives each route of routes, everything a server with deps serves, what the
// declarations of the others decide for it (stampRoutes). It answers why it could not, and each
// policy field that an operation or its module's defaults state and may not.
func StampRoutes(deps Deps, routes []Route) []string {
	stamped := composedRoutes(routes, nil)
	faults := slices.Concat(operationDefaultRefusals(routes), statedPolicyFaults(routes),
		stampRoutes(stamped, deps.routeRegistries().sortedDeclarations()))
	for index := range routes {
		routes[index].route = stamped[index]
	}
	return faults
}

func (route apiRoute) policy() Policy {
	policy := route.routeRow.policy()
	policy.ResultsScope = route.ResultsScope
	policy.ApproveOnly, policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	policy.Delegation, policy.DelegationState = route.Delegation, route.DelegationState
	return policy
}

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

// composedRows is the rows that composed holds, each as table builds it, bound to the server that
// serves it, and the name of each row of table that composed leaves out.
func composedRows(composed []Route, table []apiRoute) (rows []apiRoute, leftOut []string) {
	if composed == nil {
		return table, nil
	}
	built := make(map[string]apiRoute, len(table))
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
