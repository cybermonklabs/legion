package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) operationChain(facts routing.OperationFacts, hooks routing.Hooks) func(http.Handler) http.Handler {
	name := facts.Huma.Method + " " + facts.Huma.Path
	route, composed := s.operations[name]
	if !composed {
		panic("api: module " + facts.Module + " serves " + name + ", which the server's composition does not hold")
	}
	route.Hooks = hooks
	return func(next http.Handler) http.Handler {
		route.Handler = humaserve.Handler(route, facts, next)
		return s.routeHandler(route)
	}
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy. facts are as the
// operation's module declares them, and every operation is served at /api/v2.
func OperationNeeds(facts routing.OperationFacts) routing.HookNeeds {
	route, _ := humaserve.RouteAt(facts, core.ApiV2)
	return humaserve.NeedsOf(route, holdsHiddenDocuments(route))
}

func (s *server) requestValue(r *http.Request) *routing.Request {
	return humaserve.NewRequest(s.Server, r, s.answersBrokerLookup)
}

func (s *server) answersBrokerLookup(w http.ResponseWriter, r *http.Request, err error) bool {
	if _, ok := errors.AsType[*brokerLookupError](err); !ok {
		return false
	}
	s.writeBrokerLookupError(w, r, err)
	return true
}

func (s *server) withRequestValue(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(routing.WithRequest(r.Context(), s.requestValue(r))))
	}
}

func operationsByName(routes []core.ApiRoute) map[string]core.ApiRoute {
	operations := map[string]core.ApiRoute{}
	for _, route := range routes {
		if route.Ref.NamesOperation() {
			operations[route.Method+" "+route.Pattern] = route
		}
	}
	return operations
}
