package core

import (
	"net/http"
)

func (s *Server) RequireProjectV2(w http.ResponseWriter, r *http.Request, key string) bool {
	if _, err := s.LoadProject(r.Context(), s.StoreOf(r.Context()).Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
