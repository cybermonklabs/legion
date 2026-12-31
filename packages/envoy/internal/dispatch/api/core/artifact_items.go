package core

import (
	"net/http"
)

func (s *Server) DocumentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted DeletedDocument) (Owner, bool) {
	_, documentOwner, err := s.DocumentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, deleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return Owner{}, false
	}
	return documentOwner, true
}
