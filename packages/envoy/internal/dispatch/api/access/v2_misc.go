package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type agentsV2Query struct {
	routing.PageQuery `dispatch:"private"`
	Sort              routing.QuerySort `query:"sort" enum:"last_seen,session_id" default:"session_id"`
	After             *string           `query:"after"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	position, err := core.SessionListQuery{PageQuery: query.PageQuery, Sort: query.Sort, After: query.After}.Position(apicode.InvalidInput)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	ctx, sessionIDs, err := s.seenAgents(r.Context(), w, roster, query.Sort)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page := core.OrderedSessionPage(sessionIDs, position, func(sessionID string) string { return sessionID })
	if countOnly := query.Limit == 0; countOnly {
		page.Items = nil
	}
	rows, err := s.agentRows(ctx, roster, page.Items)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, agentPage{Page: core.NewPage(rows, page.Total, query.PageQuery), AbsenceUnknown: roster.AbsenceUnknown()})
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
