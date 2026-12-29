package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	if s.deps.TestHooksEnabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

func (s *server) withRouteOwnerRules(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	rules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	budget, storesHeads := headLockBudget(route)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := store.WithOwnerRules(r.Context(), name, rules)
		if storesHeads {
			ctx = delivery.WithLockBudget(ctx, budget)
		}
		handler(w, r.WithContext(ctx))
	}
}

// headLockBudget is how long a route waits for locks to store the heads that GitHub names beside its answer. The save of
// a plan has none, since it cannot go on without the pull request that it binds.
func headLockBudget(route apiRoute) (budget time.Duration, storesHeads bool) {
	if !slices.Contains(route.OwnerRules, store.OwnerStoresPullRequestHeads) || route.Caller.Kind == callerIssuePlan {
		return 0, false
	}
	if route.Method == http.MethodGet {
		return 100 * time.Millisecond, true
	}
	return time.Second, true
}

var everyRouteOwnerRules = []store.OwnerRule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys}

func (s *server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := context.AfterFunc(r.Context(), func() {
			s.log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}
