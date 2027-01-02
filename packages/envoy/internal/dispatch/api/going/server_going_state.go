package going

import (
	"maps"
	"net/http"
	"slices"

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

// RegisterGoingState gives s the catalogue of the command bar's writes, each held to the routes that s
// serves. A server that no composition mounts serves the routes of package api alone, and its catalogue
// leaves out each tool that writes at a module's route.
func RegisterGoingState(s *core.Server, routes []core.ApiRoute) {
	writes := maps.Clone(goingtools.WritesV2())
	if s.Deps.Routes == nil {
		served := make(map[string]bool, len(routes))
		for index := range routes {
			served[routes[index].Method+" "+routes[index].Pattern] = true
		}
		maps.DeleteFunc(writes, func(_ string, rows []goingtools.Route) bool {
			return slices.ContainsFunc(rows, func(row goingtools.Route) bool { return !served[row.Method+" "+row.Pattern] })
		})
	}
	going, err := BuildGoingCatalogueWith(routes, writes)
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

// AgentRead is handler as the command bar reads the route of path.
func AgentRead(path string, handler http.Handler) http.Handler {
	if path == "/api/v2/agents" {
		return withoutInclude(handler.ServeHTTP)
	}
	return handler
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
