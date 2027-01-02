package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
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
		s.operations[name] = route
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
		route.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) (answer []byte, allowed bool) {
			allowed = humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
				answer, err = check(ctx, request, stored)
				return err
			}, s.answersBrokerLookup)
			return answer, allowed
		}
	}
	if recovery := route.Hooks.Recovery; recovery != nil {
		route.Recovery.Keyed.NeedsPoint = recovery.Replays == routing.ReplaysEach && route.Hooks.AuthorizeStoredSuccess == nil
		route.Recovery.Keyed.Refuse = recovery.Refuse
		route.Recovery.Keyed.Replay = s.recoveryReplay(route, recovery)
	}
	if withholds := route.Hooks.WithholdsStoredSuccess; withholds != nil {
		route.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(r.Context(), s.requestValue(r), stored)
		}
	}
	if selects := route.Hooks.KeyedFor; selects != nil {
		route.KeyedFor = func(r *http.Request) (core.KeyedRoute, bool) {
			rule, selected := selects(r.Context(), s.requestValue(r))
			return core.KeyedRoute{Unkeyed: rule.Unkeyed, NeverKeyed: !rule.KeyedInInvocation}, selected
		}
	}
	return route
}

func (s *server) recoveryReplay(route core.ApiRoute, recovery *routing.Recovery) core.KeyedReplay {
	return s.ReplayFromPoint(recovery.Replays == routing.ReplaysLost, func(w http.ResponseWriter, r *http.Request, point json.RawMessage, stored []byte) {
		var answer routing.Recovered
		var refusal error
		if !humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
			answer, err = recovery.Answer(ctx, request, point)
			_, first := errors.AsType[routing.NotAsReplay](err)
			_, pointed := errors.AsType[*routing.NotAsReplay](err)
			if first || pointed {
				w.Header().Del(contracts.IdempotencyReplayedHeader)
			}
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
		status := cmp.Or(answer.Status, route.Shape.Status)
		if recovery.Replays == routing.ReplaysMerged {
			s.WriteRefreshed(w, r, status, stored, answer.Body)
			return
		}
		routing.WriteJSON(w, status, answer.Body)
	})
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
