package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
<<<<<<< refs/x/p316f:packages/envoy/internal/dispatch/api/going/server_going_state.go
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
=======
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
>>>>>>> refs/x/c2real10:packages/envoy/internal/dispatch/api/server_going_state.go
)

func RegisterGoingRunEvents(s *core.Server, deps core.Deps) {
	s.GoingRunEvents = deps.GoingRunEvents
	if s.GoingRunEvents == nil {
		s.GoingRunEvents = NewGoingRunEventSignal()
	}
}

<<<<<<< refs/x/p316f:packages/envoy/internal/dispatch/api/going/server_going_state.go
func RegisterGoingState(s *core.Server, routes []core.ApiRoute) {
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		going, err := buildGoingCatalogue(routes, version)
		if err != nil {
			// A catalogue entry naming a row this table does not hold at its version or does not
			// class as a write, a placeholder no argument of the tool fills, or a relation named in
			// neither edge family, is refused rather than mounted (going_catalogue.go).
			panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
		}
		if version == core.ApiV2 {
			s.GoingV2 = going
		} else {
			s.Going = going
		}
=======
func registerGoingState(s *server, routes []core.ApiRoute) {
	going, err := apigoing.BuildGoingCatalogueWith(routes, goingtools.WritesV2())
	if err != nil {
		// A catalogue entry naming a row this table does not hold at /api/v2 or does not class as a
		// write, a placeholder no argument of the tool fills, or a relation named in neither edge
		// family, is refused rather than mounted (going_catalogue.go).
		panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
>>>>>>> refs/x/c2real10:packages/envoy/internal/dispatch/api/server_going_state.go
	}
	s.GoingV2 = going
}

func RegisterGoingAgentReads(s *apicore.Server) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.AgentReads = agentReads
	return agentReads
}

func RegisterGoingAgentRead(agentReads *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet && GoingAgentReadRoute(route.Pattern) {
		agentReads.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}

func RegisterGoingWrites(s *apicore.Server) *http.ServeMux {
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.GoingWrites = goingWrites
	return goingWrites
}

func RegisterGoingWrite(goingWrites *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if GoingWriteRoute(route.Method, route.Pattern) {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
