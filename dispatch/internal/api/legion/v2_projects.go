package legion

import (
	"net/http"

	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"

	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

type projectPlansV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
	PlannedOrRated bool       `query:"planned_or_rated"`
}

func (s *Server) listProjectPlansV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[projectPlansV2Query](r)
	if query.From != nil && query.To != nil && !query.From.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	finished, err := s.readProjectFinished(r.Context(), key,
		workflowstore.Window{Since: query.From, Until: query.To},
		workflowstore.PlansFilter{PlannedOrRated: query.PlannedOrRated, Limit: query.Limit, Offset: query.Offset})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if texttrees.Wanted(r) {
		core.WriteTreesJSON(w, r, core.NewPage(finishedIssueReads(finished.Issues), finished.Total, query.PageQuery))
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(finished.Issues, finished.Total, query.PageQuery))
}
