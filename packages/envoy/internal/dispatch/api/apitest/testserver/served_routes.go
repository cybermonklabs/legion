//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// ServedRoutes is the routes the server mounts, composed or package api's alone. It takes a row of
// package api from the server itself, since the composition binds it to a server with no state.
func ServedRoutes(served *api.ServerForTest) []core.ApiRouteForTest {
	table := api.ServerRoutesForTest(served)
	composed := api.ServerDepsForTest(served).Routes
	if composed == nil {
		return table
	}
	own := make(map[string]core.ApiRouteForTest, len(table))
	for _, route := range table {
		own[route.Method+" "+route.Pattern] = route
	}
	routes := make([]core.ApiRouteForTest, len(composed))
	for index, module := range composed {
		route, held := own[module.Method()+" "+module.Pattern()]
		if !held {
			route = module.Route
		}
		routes[index] = route
	}
	return routes
}
