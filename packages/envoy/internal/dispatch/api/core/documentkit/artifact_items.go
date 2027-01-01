package documentkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) DocumentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted core.DeletedDocument) (core.Owner, bool) {
	_, documentOwner, err := s.DocumentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, deleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.Owner{}, false
	}
	return documentOwner, true
}
