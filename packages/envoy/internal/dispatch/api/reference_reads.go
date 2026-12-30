package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

func referenceReadsMux(s *server, routes []core.ApiRoute) *http.ServeMux {
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	for _, name := range graph.ReferenceReadRoutes {
		route, held := byName[name]
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the table does not hold")
		}
		var read http.Handler = withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.routeLayers(route))
		if gate := s.Deps.ReferenceReadGate; gate != nil {
			read = gate(read)
		}
		mux.Handle(name, read)
	}
	return mux
}
