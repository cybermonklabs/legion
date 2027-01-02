package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph/graphkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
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
	items, total, err := graphkit.Of(s.Server).DefinitionsOf(r.Context(), person.ID, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query))
}
