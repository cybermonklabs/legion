package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) getIssueCoverage(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	issueKey := r.PathValue("key")
	if err := checkkit.Of(s.Server).RequireIssueExists(r.Context(), issueKey); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	coverage, err := documentkit.Of(s.Server).IssueCoverage(r.Context(), s.StoreOf(r.Context()).Pool, who, issueKey, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	routing.WriteJSON(w, http.StatusOK, coverage)
}
