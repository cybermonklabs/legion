package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type issueRefResolved struct {
	Key string `json:"key"`
}

func (s *server) resolveIssue(w http.ResponseWriter, r *http.Request) {
	key, err := s.ResolveSeenIssueRef(r.Context(), r.URL.Query().Get("ref"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, issueRefResolved{Key: key})
}
