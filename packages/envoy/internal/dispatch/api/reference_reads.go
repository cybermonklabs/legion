package api

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
)

func referenceReadsMux(s *server, routes []core.ApiRoute) *http.ServeMux {
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	names := slices.Clone(graph.ReferenceReadRoutes)
	for _, read := range graph.ReferenceReadRoutesV2 {
		names = append(names, read.Route)
	}
	for _, name := range names {
		route, held := byName[name]
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the table does not hold")
		}
		mux.Handle(name, withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.routeLayers(route)))
	}
	return mux
}
