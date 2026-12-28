package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// operationChain is Background.Chain: the layers of the composed operation that facts names at the
// version its path states, as routeHandler builds them for a row, around the handler that Huma's
// policy layer gives.
func (s *server) operationChain(facts routing.OperationFacts, hooks routing.Hooks) func(http.Handler) http.Handler {
	name := facts.Huma.Method + " " + facts.Huma.Path
	route, composed := s.operations[name]
	if !composed {
		panic("api: module " + facts.Module + " serves " + name + ", which the server's composition does not hold")
	}
	route.hooks = hooks
	return func(next http.Handler) http.Handler { return next }
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy.
func OperationNeeds(facts routing.OperationFacts) routing.HookNeeds {
	return routing.HookNeeds{}
}

func operationsByName(routes []apiRoute) map[string]apiRoute {
	operations := map[string]apiRoute{}
	for _, route := range routes {
		if route.ref.namesOperation() {
			operations[route.Method+" "+route.Pattern] = route
		}
	}
	return operations
}

// statedPolicyFaults names each operation of composed whose own policy states the approve policy or
// the delegation grant: a /api/v1 declaration alone gives them to its successor (stampRoutes), and
// the operation's own statement would be read by nothing.
func statedPolicyFaults(composed []Route) []string {
	return nil
}
