package main

import (
	"context"
	"net/http"
)

type dispatchPrivateKey struct{}

func dispatchPrivateRequest(r *http.Request) bool {
	allowed, _ := r.Context().Value(dispatchPrivateKey{}).(bool)
	return allowed
}

type privateRoutes struct {
	mux  refusalCheckedRoutes
	deps *listenerDeps
}

func (v privateRoutes) Handle(pattern string, handler http.Handler) {
	v.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatch := v.deps.dispatchPrincipal != "" && verifiedPrincipal(r) == v.deps.dispatchPrincipal
		if dispatch {
			r = r.WithContext(context.WithValue(r.Context(), dispatchPrivateKey{}, true))
		}
		if v.deps.consumers != nil && v.deps.consumers.noConsumerGrant && !dispatch {
			switch pattern {
			case "/v1", "/v1/", subscribeRoute, "/v1/interests/unsubscribe", "/v1/sessions/", livenessRenewalPattern, relaySocketPattern:
			default:
				writeJSONError(w, http.StatusForbidden, "this listener serves its lists, roles and messages to Dispatch alone")
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
}

func (v privateRoutes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	v.Handle(pattern, http.HandlerFunc(handler))
}
