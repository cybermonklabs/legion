package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Route is one route a module of package api serves, as the composition of the modules reads it:
// the module whose registry declares it, its method and the pattern it is served at, its policy
// with the module's defaults, whether it has a handler, and the key a module's handler is bound
// to it by.
type Route struct {
	Route        ApiRoute       `json:"-" dispatch:"private"`
	ModuleForAPI string         `json:"-" dispatch:"private"`
	Defaults     routing.Policy `json:"-" dispatch:"private"`
}

// Module is the module whose registry declares the route.
func (r Route) Module() string { return r.ModuleForAPI }

// Method is the route's HTTP method.
func (r Route) Method() string { return r.Route.Method }

// Pattern is the whole pattern the route is served at.
func (r Route) Pattern() string { return r.Route.Pattern }

// Ref is the reference of the declaration the route was mounted from.
func (r Route) Ref() RouteRef { return r.Route.Ref }

// Policy is the route's policy, each field its declaration leaves at its zero value taken from its
// module's defaults.
func (r Route) Policy() routing.Policy { return r.Route.Policy().WithDefaults(r.Defaults) }

// Handled reports whether the route has a handler.
func (r Route) Handled() bool { return r.Route.Handler != nil }

// HandlerKey is the key that names the route's handler where a module serves it.
func (r Route) HandlerKey() HandlerKey { return r.Route.HandlerKey }

func (route ApiRoute) Policy() routing.Policy {
	policy := route.RouteRow.policy()
	policy.ResultsScope = route.ResultsScope
	policy.ApproveOnly, policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	policy.Delegation, policy.DelegationState = route.Delegation, route.DelegationState
	return policy
}
