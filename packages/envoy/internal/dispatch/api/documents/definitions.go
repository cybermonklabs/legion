package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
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
	ctx := r.Context()
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	visibility := access.VisibilityArgument(viewer)
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select `+graphkit.DefinitionColumns+`, count(*) over () from definitions where person = $1 and `+core.DefinitionVisible("definitions", "$5")+`
		order by created_at desc, id desc limit $3 offset $4`,
		person.ID, conversationkit.IntervalOf(core.SideQuestionWait), query.Limit, query.Offset, visibility)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	items, total := []graphkit.DefinitionRead{}, 0
	for rows.Next() {
		read, err := graphkit.ScanDefinition(rows, &total)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		items = append(items, read)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(items) == 0 && query.Offset > 0 {
		if err := s.Deps.Store.Pool.QueryRow(ctx, `select count(*) from definitions where person = $1 and `+
			core.DefinitionVisible("definitions", "$2"), person.ID, visibility).Scan(&total); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query))
}
