package delivery

import (
	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type ciReconcilePassesV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           *time.Time `query:"from"`
	To             *time.Time `query:"to"`
}

func (s *Server) listCIReconcilePassesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[ciReconcilePassesV2Query](r)
	from := query.From
	if from == nil && query.To != nil {
		from = new(query.To.Add(-core.CiPassWindow))
	}
	if from != nil && query.To != nil && !from.Before(*query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "from must be before to")
		return
	}
	passes, err := ciPassesWithin(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow(), from, query.To)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(passes, query.PageQuery))
}
