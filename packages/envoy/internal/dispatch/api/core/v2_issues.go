package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) RequireResultV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, MissingResultV2(id), routing.ProjectPathResult)
}
