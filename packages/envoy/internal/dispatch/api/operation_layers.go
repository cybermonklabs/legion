package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"slices"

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
	return func(next http.Handler) http.Handler {
		route.Handler = next.ServeHTTP
		if !facts.Generated && reportsWriteRecipients(route) {
			route.Handler = answersThroughWriteJSON(next)
		}
		return s.routeHandler(route)
	}
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy.
func OperationNeeds(facts routing.OperationFacts) routing.HookNeeds {
	route := routeFromPolicy(facts)
	return routing.HookNeeds{
		Project:       route.Method != http.MethodGet && route.Scope == scopeProject,
		DocumentOwner: holdsHiddenDocuments(route),
		ID:            route.IDs != nil && resolves(*route.IDs),
	}
}

// answersThroughWriteJSON hands WriteJSON each answer that Huma writes for a typed operation. Huma
// writes the status and then the encoded body, and the layer that names a write's recipients adds
// them to the value that WriteJSON is given.
func answersThroughWriteJSON(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &heldAnswer{ResponseWriter: w}
		next.ServeHTTP(answer, r)
		switch {
		case answer.body.Len() > 0 && w.Header().Get("Content-Type") == "application/json":
			WriteJSON(w, answer.status, json.RawMessage(answer.body.Bytes()))
		case answer.status != 0:
			w.WriteHeader(answer.status)
			if answer.body.Len() == 0 {
				return
			}
			if _, err := w.Write(answer.body.Bytes()); err != nil {
				slog.Warn("dispatch: write an operation's answer failed", "error", err)
			}
		}
	}
}

type heldAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (answer *heldAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *heldAnswer) Write(content []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(content)
}

func (answer *heldAnswer) Unwrap() http.ResponseWriter { return answer.ResponseWriter }

func operationsByName(routes []apiRoute) map[string]apiRoute {
	operations := map[string]apiRoute{}
	for _, route := range routes {
		if route.ref.namesOperation() {
			operations[route.Method+" "+route.Pattern] = route
		}
	}
	return operations
}

// operationDefaultRefusals is defaultRefusals over the module of each operation of composed.
func operationDefaultRefusals(composed []Route) []string {
	var refused []string
	for _, route := range composed {
		if route.binding != nil {
			facts := route.binding.Facts()
			refused = append(refused, defaultRefusals(facts.Module, facts.Defaults)...)
		}
	}
	slices.Sort(refused)
	return slices.Compact(refused)
}

// statedPolicyFaults names each operation of composed whose own policy states the approve policy or
// the delegation grant: a /api/v1 declaration alone gives them to its successor (stampRoutes), and
// the operation's own statement would be read by nothing.
func statedPolicyFaults(composed []Route) []string {
	var faults []string
	for _, route := range composed {
		if route.binding == nil {
			continue
		}
		stated := reflect.ValueOf(route.binding.Facts().Policy)
		for _, name := range []string{"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "Delegation", "DelegationState"} {
			if !stated.FieldByName(name).IsZero() {
				faults = append(faults, route.Method()+" "+route.Pattern()+": its policy states "+name)
			}
		}
	}
	return faults
}
