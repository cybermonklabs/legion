package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type agentsV2Query struct {
	core.SessionListQuery `dispatch:"private"`
}

type agentPageV2 struct {
	core.Page[core.AgentResponse] `dispatch:"private"`
	AbsenceUnknown                bool `json:"absence_unknown,omitempty"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	position, err := query.Position()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, sessionIDs, ok := s.seenAgents(w, r, query.Sort)
	if !ok {
		return
	}
	page := core.OrderedSessionPage(sessionIDs, position, func(sessionID string) string { return sessionID })
	rows, err := s.agentRows(r.Context(), roster, page.Items)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, agentPageV2{
		Page: core.NewPage(rows, page.Total, query.PageQuery), AbsenceUnknown: roster.AbsenceUnknown(),
	})
}

type usersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type signedInUserV2 struct {
	Login string  `json:"login"`
	Name  *string `json:"name"`
}

func (s *Server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `select email, name from people order by email`)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (signedInUserV2, error) {
		var user signedInUserV2
		err := row.Scan(&user.Login, &user.Name)
		return user, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}
