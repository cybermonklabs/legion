package issues

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type priorityActsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           routing.QuerySort `query:"sort" enum:"at" default:"-at"`
}

func (s *Server) listPriorityActsV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.priorityHeld(r.Context(), id); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[priorityActsV2Query](r)
	acts, err := priorityActsOf(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !query.Sort.Descending {
		slices.Reverse(acts)
	}
	page := core.PageOf(acts, query.PageQuery)
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, page)
}
