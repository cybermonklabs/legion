package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

// referenceReadsMux is the mux of the single reads that a read of several records takes. Huma makes
// the handler of a module's operation as it mounts it, so operationChain adds the reads that an
// operation serves.
func referenceReadsMux(s *server, routes []core.ApiRoute) *http.ServeMux {
	byName := make(map[string]core.ApiRoute, len(routes))
	for _, route := range routes {
		byName[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	for _, name := range referenceReadRoutes() {
		route, held := byName[name]
		if !held && s.Deps.Routes == nil {
			// A table that no composition mounts lacks each route that a module's operation serves.
			continue
		}
		if !held {
			panic("api.Register: the read of several records names " + name + ", a route the server does not hold")
		}
		switch {
		case !route.Ref.NamesOperation():
			s.mountReferenceRead(mux, route)
		case route.Handler != nil:
			route.Handler = s.withRequestValue(route.Handler)
			s.mountReferenceRead(mux, route)
		}
	}
	return mux
}

func referenceReadRoutes() []string {
	names := slices.Clone(graph.ReferenceReadRoutes)
	for _, read := range graph.ReferenceReadRoutesV2 {
		names = append(names, read.Route)
	}
	return names
}

func (s *server) mountReferenceRead(mux *http.ServeMux, route core.ApiRoute) {
	mux.Handle(route.Method+" "+route.Pattern, withMountedRoute(route, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.answers(route)))
}
