package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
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
	s.GoingV2, s.GoingPlans = going, Of(s)
}

func RegisterGoingAgentReads(s *apicore.Server, sources map[string]core.GoingReadRows) *http.ServeMux {
	agentReads := http.NewServeMux()
	s.AgentReads, s.AgentReadRoutes = agentReads, agentReads
	s.GoingReadSources = sources
	return agentReads
}

func RegisterGoingAgentRead(mounts map[[2]string]bool, agentReads *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if (route.Method == http.MethodGet || route.Kind == core.KindComputation) && mounts[[2]string{route.Method, route.Pattern}] {
		if route.Pattern == "/api/v2/agents" {
			handler = withoutInclude(handler)
		}
		agentReads.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}

// withoutInclude keeps from the command bar what the list of agents brings only on request: the pods,
// whose read records demand, and the asks that wait for a person.
func withoutInclude(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("include") {
			core.WriteError(w, r, apicode.InvalidQuery, "the command bar reads the list of agents without include")
			return
		}
		handler(w, r)
	}
}

func RegisterGoingWrites(s *apicore.Server) *http.ServeMux {
	// Only command-write routes are mounted here, never the document socket or
	// any other HTTP handler that would resolve the caller again.
	goingWrites := http.NewServeMux()
	s.GoingWrites = goingWrites
	return goingWrites
}

func RegisterGoingWrite(mounts map[[2]string]bool, goingWrites *http.ServeMux, route core.ApiRoute, handler http.HandlerFunc) {
	if route.Method == http.MethodGet || route.Kind == core.KindComputation {
		return
	}
	if mounts[[2]string{route.Method, route.Pattern}] {
		goingWrites.HandleFunc(route.Method+" "+route.Pattern, handler)
	}
}
