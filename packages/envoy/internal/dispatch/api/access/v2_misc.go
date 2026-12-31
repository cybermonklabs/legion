package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type agentsV2Query struct {
	core.SessionListQuery `dispatch:"private"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	if err := query.CheckPosition(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.SessionPage(rows, query.SessionListQuery, func(row core.AgentResponse) string { return row.SessionID }))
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
