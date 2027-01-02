package humaserve

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// InternalRouteOf is the route that the server serves the operation of facts as at its address under
// core.InternalPrefix, and false where the operation states none. It is a route of /api/v2 that keeps
// the operation's own method and path as its row's (core.ApiRoute.RowAddress), so each rule that finds
// a route by its address decides the same at both. facts are as RouteAt takes them.
func InternalRouteOf(facts routing.OperationFacts) (core.ApiRoute, bool) {
	registered, served := facts.InternalRegistration()
	if !served {
		return core.ApiRoute{}, false
	}
	route := routeOf(facts, registered)
	route.OfRow = core.RowAddress{Method: facts.Huma.Method, Pattern: facts.Huma.Path}
	return route, true
}
