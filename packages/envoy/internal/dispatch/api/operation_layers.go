package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) operationChain(facts routing.OperationFacts) func(http.Handler) http.Handler {
	name := facts.Huma.Method + " " + facts.Huma.Path
	route, composed := s.operations[name]
	if !composed {
		panic("api: module " + facts.Module + " serves " + name + ", which the server's composition does not hold")
	}
	return func(next http.Handler) http.Handler {
		route.Handler = humaserve.Handler(route, facts, next)
		if slices.Contains(referenceReadRoutes(), route.Method+" "+route.Pattern) {
			s.mountReferenceRead(s.ReferenceReads, route)
		}
		return s.routeHandler(route)
	}
}

func (s *server) withKeyedHooks(route core.ApiRoute) core.ApiRoute {
	if check := route.Hooks.AuthorizeRequestKey; check != nil {
		route.AuthorizeRequestKey = func(w http.ResponseWriter, r *http.Request) bool {
			return humaserve.Authorize(s.Server, w, r, check, s.answersBrokerLookup)
		}
	}
	if check := route.Hooks.AuthorizeStoredSuccess; check != nil {
		route.AuthorizeStoredSuccess = s.judgedBy(check)
	}
	if withholds := route.Hooks.WithholdsStoredSuccess; withholds != nil {
		route.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(r.Context(), s.requestValue(r), stored)
		}
	}
	if recovery := route.Hooks.Recovery; recovery != nil {
		route.Recovery.Keyed = s.recoveredBy(recovery, route.Shape.Status)
	}
	if selects := route.Hooks.KeyedFor; selects != nil {
		route.KeyedFor = func(r *http.Request) (core.KeyedRoute, bool) {
			rule, selected := selects(r.Context(), s.requestValue(r))
			return s.keyedBy(rule, route.Shape.Status), selected
		}
	}
	return route
}

func (s *server) keyedBy(rule routing.KeyedRule, status int) core.KeyedRoute {
	var keyed core.KeyedRoute
	if rule.Recovery != nil {
		keyed = s.recoveredBy(rule.Recovery, status)
	}
	keyed.Unkeyed, keyed.NeverKeyed, keyed.Fault = rule.Unkeyed, !rule.KeyedInInvocation, rule.Fault()
	if reads := rule.ReadsRow; reads != nil {
		keyed.ReadsRow = func(w http.ResponseWriter, r *http.Request) bool {
			return humaserve.Authorize(s.Server, &core.ReplayedRefusal{ResponseWriter: w}, r, reads, s.answersBrokerLookup)
		}
	}
	if check := rule.AuthorizeStoredSuccess; check != nil {
		keyed = keyed.JudgingKeptSuccess(s.judgedBy(check))
	}
	return keyed
}

func (s *server) judgedBy(check func(context.Context, *routing.Request, []byte) ([]byte, error)) func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool) {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) (answer []byte, allowed bool) {
		allowed = humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
			answer, err = check(ctx, request, stored)
			return err
		}, s.answersBrokerLookup)
		return answer, allowed
	}
}

func (s *server) recoveredBy(recovery *routing.Recovery, declared int) core.KeyedRoute {
	keyed := core.KeyedRoute{NeedsPoint: recovery.Replays == routing.ReplaysEach, Resumes: recovery.Resumes, Refuse: recovery.Refuse}
	keyed.Replay = s.ReplayFromPoint(recovery.Replays == routing.ReplaysLost, func(w http.ResponseWriter, r *http.Request, point json.RawMessage, stored []byte) {
		var answer routing.Recovered
		var refusal error
		if !humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
			answer, err = recovery.Answer(ctx, request, point)
			if recovery.Refuse != nil {
				refusal, err = err, nil
			}
			return err
		}, s.answersBrokerLookup) {
			return
		}
		if refusal != nil {
			recovery.Refuse(w, r, refusal, point)
			return
		}
		status := cmp.Or(answer.Status, declared)
		if recovery.Replays == routing.ReplaysMerged {
			s.WriteRefreshed(w, r, status, stored, answer.Body)
			return
		}
		routing.WriteJSON(w, status, answer.Body)
	})
	return keyed
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy. facts are as the
// operation's module declares them, and every operation is served at /api/v2.
func OperationNeeds(facts routing.OperationFacts) routing.HookNeeds {
	route, _ := humaserve.RouteAt(facts, core.ApiV2)
	return humaserve.NeedsOf(route, usecases.HoldsHiddenDocuments(route))
}

func (s *server) requestValue(r *http.Request) *routing.Request {
	return humaserve.NewRequest(s.Server, r, s.answersBrokerLookup)
}

func (s *server) answersBrokerLookup(w http.ResponseWriter, r *http.Request, err error) bool {
	return (&apiaccess.Server{Server: s.Server}).AnswersBrokerLookup(w, r, err)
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
