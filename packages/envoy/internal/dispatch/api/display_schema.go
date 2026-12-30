package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) guardDisplayAnswer(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state := &texttrees.DisplaySchemaState{}
		r = r.WithContext(context.WithValue(r.Context(), texttrees.DisplaySchemaKey{}, state))
		answer := &core.DisplaySchemaWriter{ResponseWriter: w, Server: s.Server, Request: r, State: state}
		handler(answer, r)
	}
}
