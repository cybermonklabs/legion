package api

import (
	"cmp"
	"context"
	"log/slog"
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
	authorized := func(check func(context.Context, *routing.Request) error) func(http.ResponseWriter, *http.Request) bool {
		if check == nil {
			return nil
		}
		return func(w http.ResponseWriter, r *http.Request) bool {
			return humaserve.Authorize(s.Server, w, r, check, s.answersBrokerLookup)
		}
	}
	route.AuthorizeBeforeRun = authorized(route.Hooks.AuthorizeBeforeRun)
	route.AuthorizeRequestKey = authorized(route.Hooks.AuthorizeRequestKey)
	if check := route.Hooks.AuthorizeStoredSuccess; check != nil {
		route.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) (answer []byte, allowed bool) {
			allowed = humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
				answer, err = check(ctx, request, stored)
				return err
			}, s.answersBrokerLookup)
			return answer, allowed
		}
	}
	if keeps := route.Hooks.KeepsDecision; keeps != nil {
		route.KeepsDecision = func(r *http.Request, owner, key string) (bool, error) {
			return keeps(r.Context(), s.requestValue(r), owner, key)
		}
	}
	if decision := route.Hooks.BeforeClaim; decision != nil {
		route.Recovery.Keyed.ReplayBeforeClaim = s.replayDecision(route.Shape.Status, decision)
	}
	if withholds := route.Hooks.WithholdsStoredSuccess; withholds != nil {
		route.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(r.Context(), s.requestValue(r), stored)
		}
	}
	if selects := route.Hooks.KeyedFor; selects != nil {
		route.KeyedFor = func(r *http.Request) (core.KeyedRoute, bool) {
			rule, selected := selects(r.Context(), s.requestValue(r))
			keyed := core.KeyedRoute{Unkeyed: rule.Unkeyed, NeverKeyed: !rule.KeyedInInvocation}
			if rule.BeforeClaim != nil {
				keyed.ReplayBeforeClaim = s.replayDecision(route.Shape.Status, rule.BeforeClaim)
			}
			return keyed, selected
		}
	}
	return route
}

// replayDecision answers a keyed write from the decision that its module keeps, with status where the decision
// states none, and reports whether it answered.
func (s *server) replayDecision(
	status int, decision func(ctx context.Context, request *routing.Request, owner, key, digest string) (routing.Recovered, bool, error),
) func(w http.ResponseWriter, r *http.Request, owner, key, digest string) bool {
	return func(w http.ResponseWriter, r *http.Request, owner, key, digest string) bool {
		var answer routing.Recovered
		var kept bool
		allowed := humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
			answer, kept, err = decision(ctx, request, owner, key, digest)
			if !kept && err == nil {
				return nil
			}
			if sent, present, unreadable := core.RequestKeyHeader(r); present && unreadable == nil {
				sent.Echo(w)
			}
			if kept {
				w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			}
			return err
		}, s.answersBrokerLookup)
		if allowed && kept {
			answerDecision(w, cmp.Or(answer.Status, status), answer.Body)
		}
		return !allowed || kept
	}
}

func answerDecision(w http.ResponseWriter, status int, body any) {
	stored, raw := body.([]byte)
	if !raw {
		routing.WriteJSON(w, status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(stored); err != nil {
		slog.Warn("dispatch: write a kept decision failed", "error", err)
	}
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy. facts are as the
// operation's module declares them, and every operation is served at version 2.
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
