package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// Route is one route that a module serves, as the composition of the modules reads it: a row of
// package api's table, or a module's operation at one version of the API. Binding is the
// operation's, and nil for a row.
type Route struct {
	Route        ApiRoute         `json:"-" dispatch:"private"`
	ModuleForAPI string           `json:"-" dispatch:"private"`
	Defaults     routing.Policy   `json:"-" dispatch:"private"`
	Binding      *routing.Binding `json:"-" dispatch:"private"`
}

// Module is the module that declares the route.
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

// Handled reports whether the route has a handler. An operation's is its binding's, since the
// operation runs only inside Huma, whose middleware runs the route's layers.
func (r Route) Handled() bool {
	if r.Binding != nil {
		return r.Binding.Handled()
	}
	return r.Route.Handler != nil
}

// HandlerKey is the key that names the route's handler where a module serves it.
func (r Route) HandlerKey() HandlerKey { return r.Route.HandlerKey }

func (route ApiRoute) Policy() routing.Policy {
	policy := route.RouteRow.policy()
	policy.ResultsScope = route.ResultsScope
	policy.ApproveOnly, policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	policy.Delegation, policy.DelegationState = route.Delegation, route.DelegationState
	return policy
}
