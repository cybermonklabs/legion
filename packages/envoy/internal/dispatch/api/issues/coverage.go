package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) getIssueCoverage(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	issueKey := r.PathValue("key")
	if err := s.RequireIssueExists(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	coverage, err := s.IssueCoverage(r.Context(), s.Deps.Store.Pool, who, issueKey, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, coverage)
}
