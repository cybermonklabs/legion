package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	name := route.Method + " " + route.Pattern
	rules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(store.WithOwnerRules(r.Context(), name, rules)))
	}
}

var everyRouteOwnerRules = []store.OwnerRule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse}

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
