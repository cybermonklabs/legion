package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
)

type myDefinitionsQuery struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listMyDefinitions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myDefinitionsQuery](r).PageQuery
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	items, total, err := graphkit.Of(s.Server).DefinitionsOf(r.Context(), person.ID, viewer, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query))
}
