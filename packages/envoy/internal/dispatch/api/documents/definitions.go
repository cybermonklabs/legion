package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type myDefinitionsQuery struct {
	core.PageQuery `dispatch:"private"`
	PageToken      *string `query:"page_token"`
}

func (s *Server) listMyDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myDefinitionsQuery](r).PageQuery
	items, total, next, err := graphkit.Of(s.Server).DefinitionsOf(r.Context(), person.ID, *core.V2Page(r), query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewNextPage(items, total, query, next))
}
