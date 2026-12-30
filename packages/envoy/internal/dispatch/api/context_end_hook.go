package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *server) routeOwnHandler(route core.ApiRoute) http.HandlerFunc {
	if s.Deps.TestHooksEnabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

func (s *server) withRouteOwnerRules(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	declare := ownerRulesOf(route)
	budget, storesHeads := headLockBudget(route)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := declare(r.Context())
		if storesHeads {
			ctx = delivery.WithLockBudget(ctx, budget)
		}
		handler(w, r.WithContext(ctx))
	}
}

func headLockBudget(route core.ApiRoute) (budget time.Duration, storesHeads bool) {
	if !slices.Contains(route.OwnerRules, store.OwnerStoresPullRequestHeads) || route.Caller.Kind == core.CallerIssuePlanForAPI {
		return 0, false
	}
	if route.Method == http.MethodGet {
		return 100 * time.Millisecond, true
	}
	return time.Second, true
}

func (*server) judgeOwnerRules(ctx context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{marked: ownerRulesOf(*step.Route)(ctx)}, nil
}

func ownerRulesOf(route core.ApiRoute) func(context.Context) context.Context {
	name := route.Method + " " + route.Pattern
	rules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	return func(ctx context.Context) context.Context {
		return store.WithOwnerRules(ctx, name, rules)
	}
}

var everyRouteOwnerRules = []store.OwnerRule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys}

func (s *server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := context.AfterFunc(r.Context(), func() {
			s.Log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}
