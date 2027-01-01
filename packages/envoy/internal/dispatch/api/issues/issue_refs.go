package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) resolveIssue(w http.ResponseWriter, r *http.Request) {
	key, err := s.ResolveSeenIssueRef(r.Context(), r.URL.Query().Get("ref"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.IssueRefResolved{Key: key})
}
