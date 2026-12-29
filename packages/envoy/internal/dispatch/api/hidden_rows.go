package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) requireAskReads(w http.ResponseWriter, r *http.Request) bool {
	return s.RequireCallerReads(w, r, pgx.ErrNoRows, routing.ProjectPathAsk)
}
