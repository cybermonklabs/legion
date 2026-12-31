package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

func referenceReadsMux(s *server, routes []core.ApiRoute) *http.ServeMux {
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	for _, read := range slices.Concat(graph.ReferenceReadRoutes, graph.ReferenceReadRoutesV2) {
		name, _, _ := strings.Cut(read, "?")
		route, held := byName[name]
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the table does not hold")
		}
		var handler http.Handler = withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.routeLayers(route))
		if gate := s.Deps.ReferenceReadGate; gate != nil {
			handler = gate(handler)
		}
		mux.Handle(name, handler)
	}
	return mux
}
