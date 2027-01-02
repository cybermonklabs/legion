package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
			return humaserve.Authorize(s.Server, w, r, check, s.answersOwnError)
		}
	}
	route.AuthorizeBeforeRun = authorized(route.Hooks.AuthorizeBeforeRun)
	route.AuthorizeRequestKey = authorized(route.Hooks.AuthorizeRequestKey)
	if check := route.Hooks.AuthorizeStoredSuccess; check != nil {
		route.AuthorizeStoredSuccess = s.judgesStoredSuccess(check)
	}
	if withholds := route.Hooks.WithholdsStoredSuccess; withholds != nil {
		route.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(r.Context(), s.requestValue(r), stored)
		}
	}
	route.Recovery.Keyed = s.withRecovery(route.Recovery.Keyed, route, route.Hooks.Recovery, route.Hooks.AuthorizeStoredSuccess != nil)
	if keeps := route.Hooks.KeepsDecision; keeps != nil {
		route.KeepsDecision = func(r *http.Request, owner, key string) (bool, error) {
			return keeps(r.Context(), s.requestValue(r), owner, key)
		}
	}
	if decision := route.Hooks.BeforeClaim; decision != nil {
		route.Recovery.Keyed.ReplayBeforeClaim = s.replayDecision(route.Shape.Status, decision)
	}
	if selects := route.Hooks.KeyedFor; selects != nil {
		mounted := route
		route.KeyedFor = func(r *http.Request) (core.KeyedRoute, bool) {
			rule, selected := selects(r.Context(), s.requestValue(r))
			return s.keyedByRule(mounted, rule), selected
		}
	}
	if withholds := route.Hooks.WithholdsStoredSuccess; withholds != nil {
		route.WithholdsStoredSuccess = func(r *http.Request, stored []byte) (bool, error) {
			return withholds(r.Context(), s.requestValue(r), stored)
		}
	}
	if selects := route.Hooks.KeyedFor; selects != nil {
		route.KeyedFor = func(r *http.Request) (core.KeyedRoute, bool) {
			rule, selected := selects(r.Context(), s.requestValue(r))
			return core.KeyedRoute{Unkeyed: rule.Unkeyed, NeverKeyed: !rule.KeyedInInvocation}, selected && rule.Unkeyed
		}
	}
	return route
}

func (s *server) keyedByRule(route core.ApiRoute, rule routing.KeyedRule) core.KeyedRoute {
	if rule.Unkeyed {
		return core.KeyedRoute{Unkeyed: true, NeverKeyed: !rule.KeyedInInvocation}
	}
	keyed := s.withRecovery(route.Keyed(), route, rule.Recovery, route.Hooks.AuthorizeStoredSuccess != nil)
	keyed.Resumes, keyed.Fault = keyed.Resumes || rule.Resumes, ruleFault(route, rule)
	if check := rule.ReadsRow; check != nil {
		keyed.ReadsRow = func(w http.ResponseWriter, r *http.Request) bool {
			refused := &core.ReplayedRefusal{ResponseWriter: w}
			return humaserve.Authorize(s.Server, refused, r, func(ctx context.Context, request *routing.Request) error {
				err := check(ctx, request)
				refusal, ok := errors.AsType[*apicode.Refused](err)
				refused.Hidden = ok && refusal.Code.Status() == http.StatusNotFound
				return err
			}, s.answersOwnError)
		}
	}
	return keyed
}

func ruleFault(route core.ApiRoute, rule routing.KeyedRule) error {
	switch {
	case rule.Recovery != nil && !slices.Contains(route.Hooks.Recoveries, rule.Recovery):
		return fmt.Errorf("the rule that KeyedFor selected gives a Recovery that the Recoveries of %s %s do not list", route.Method, route.Pattern)
	case rule.Resumes && (rule.Recovery == nil || rule.Recovery.Replays != routing.ReplaysEach):
		return fmt.Errorf("the rule that KeyedFor selected for %s %s Resumes, which stands with a Recovery under ReplaysEach alone", route.Method, route.Pattern)
	}
	return nil
}

func (s *server) judgesStoredSuccess(
	check func(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error),
) func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool) {
	return func(w http.ResponseWriter, r *http.Request, stored []byte) (answer []byte, allowed bool) {
		allowed = humaserve.Authorize(s.Server, w, r, func(ctx context.Context, request *routing.Request) (err error) {
			answer, err = check(ctx, request, stored)
			return err
		}, s.answersOwnError)
		return answer, allowed
	}
}

func (s *server) withRecovery(keyed core.KeyedRoute, route core.ApiRoute, recovery *routing.Recovery, judged bool) core.KeyedRoute {
	if recovery != nil {
		keyed.NeedsPoint = recovery.Replays == routing.ReplaysEach && !judged
		keyed.Refuse = recovery.Refuse
		keyed.Replay = s.recoveryReplay(route, recovery)
	}
	return keyed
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
		}, s.answersOwnError) {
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
			if !kept {
				return err
			}
			if sent, present, unreadable := core.RequestKeyHeader(r); present && unreadable == nil {
				sent.Echo(w)
			}
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			return err
		}, s.answersOwnError)
		if allowed && kept {
			routing.WriteJSON(w, cmp.Or(answer.Status, status), answer.Body)
		}
		return !allowed || kept
	}
}

// OperationNeeds is the hooks that the layers of an operation read, by its policy. facts are as the
// operation's module declares them, and every operation is served at version 2.
func OperationNeeds(facts routing.OperationFacts) routing.HookNeeds {
	route, _ := humaserve.RouteAt(facts, core.ApiV2)
	return humaserve.NeedsOf(route, usecases.HoldsHiddenDocuments(route))
}

func (s *server) requestValue(r *http.Request) *routing.Request {
	return humaserve.NewRequest(s.Server, r, s.answersOwnError)
}

func (s *server) answersOwnError(w http.ResponseWriter, r *http.Request, err error) bool {
	return (&apiaccess.Server{Server: s.Server}).AnswersBrokerLookup(w, r, err) || (&apiissues.Server{Server: s.Server}).AnswersOwnRefusal(w, r, err)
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
