package going

import (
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

func RegisterGoingState(s *core.Server, routes []core.ApiRoute) {
	writes := goingtools.WritesV2()
	if s.Deps.Routes == nil {
		// A table that no composition mounts lacks each route that a module's operation serves.
		writes = servedWrites(writes, routes)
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

func servedWrites(writes map[string][]goingtools.Route, routes []core.ApiRoute) map[string][]goingtools.Route {
	served := make(map[string]bool, len(routes))
	for _, route := range routes {
		if route.Version == core.ApiV2 {
			served[route.Method+" "+route.Pattern] = true
		}
	}
	kept := make(map[string][]goingtools.Route, len(writes))
	for tool, rows := range writes {
		rows = slices.DeleteFunc(slices.Clone(rows), func(row goingtools.Route) bool { return !served[row.Method+" "+row.Pattern] })
		if len(rows) > 0 {
			kept[tool] = rows
		}
	}
	return kept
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
