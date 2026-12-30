package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) guardDisplayAnswer(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state := &core.DisplaySchemaState{}
		r = r.WithContext(context.WithValue(r.Context(), core.DisplaySchemaKey{}, state))
		answer := &core.DisplaySchemaWriter{ResponseWriter: w, Server: s.Server, Request: r, State: state}
		handler(answer, r)
	}
}
