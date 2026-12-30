package access

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type projectIssuesV2Query struct {
	core.IssueFiltersV2 `dispatch:"private"`
}

func (s *Server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !viewer.All && !slices.Contains(viewer.Sees, key) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	filters := core.V2Query[projectIssuesV2Query](r).IssueFiltersV2
	if core.IssueListContinuationRefused(w, r, filters) {
		return
	}
	s.AnswerIssueListV2(w, r, viewer, []string{key}, nil, filters, core.RequestKeyLogin(caller, human))
}
