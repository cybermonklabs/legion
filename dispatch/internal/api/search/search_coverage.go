package search

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/embedqueue"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func (s *Server) searchCoverage(w http.ResponseWriter, r *http.Request) {
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	missesProject, err := core.MissesProject(r.Context(), s.Deps.Store.Pool, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if missesProject || !viewer.Open {
		core.WriteError(w, r, apicode.NotFound,
			"no search coverage report is this credential's to read: the report counts the items of every project, and this credential may not read every project or every item of one")
		return
	}
	identity := ""
	if s.Deps.Embedder != nil {
		identity = s.Deps.Embedder.Identity()
	}
	report, err := embedqueue.Coverage(r.Context(), s.Deps.Store, identity)
	switch {
	case errors.Is(err, embedqueue.ErrCoverageTimedOut):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageTimeout,
			"the search coverage statement did not finish within its %s bound, so its counts are unknown: this is not a count of zero; try again later", embedqueue.CoverageStatementTimeout()))
	case errors.Is(err, embedqueue.ErrCoverageNotFilled):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageNotFilled,
			"%s; try again later", embedqueue.ErrCoverageNotFilled))
	case errors.Is(err, embedqueue.ErrCoverageFoldBehind):
		s.WriteHandlerError(w, r, core.Errorf(apicode.SearchCoverageFoldBehind,
			"%s; try again later", embedqueue.ErrCoverageFoldBehind))
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		routing.WriteJSON(w, http.StatusOK, report)
	}
}
