package going

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apicore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
)

func RegisterGoingRunEvents(s *core.Server, deps core.Deps) {
	s.GoingRunEvents = deps.GoingRunEvents
	if s.GoingRunEvents == nil {
		s.GoingRunEvents = NewGoingRunEventSignal()
	}
}

func RegisterGoingState(s *core.Server, routes []core.ApiRoute) {
	going, err := BuildGoingCatalogueWith(routes, goingtools.WritesV2())
	if err != nil {
		// A catalogue entry naming a row this table does not hold at /api/v2 or does not class as a
		// write, a placeholder no argument of the tool fills, or a relation named in neither edge
		// family, is refused rather than mounted (going_catalogue.go).
		panic("api.Register: the route table holds a row the going catalogue cannot hold: " + err.Error())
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
