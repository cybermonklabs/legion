package legion

import (
	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type projectPlansV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	PlannedOrRated bool       `query:"planned_or_rated"`
}

func (s *Server) listProjectPlansV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireProjectV2(w, r, key) {
		return
	}
	query := core.V2Query[projectPlansV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.Deps.Store.Pool, key, workflowstore.Window{Since: query.From, Until: query.To}, workflowstore.PlansFilter{PlannedOrRated: query.PlannedOrRated})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(finished.Issues, query.PageQuery))
}
