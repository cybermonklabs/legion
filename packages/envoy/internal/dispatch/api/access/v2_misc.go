package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type agentsV2Query struct {
	routing.PageQuery `dispatch:"private"`
	PageToken         *string           `query:"page_token"`
	Sort              routing.QuerySort `query:"sort" enum:"last_seen,session_id" default:"session_id"`
}

var agentsBySessionID = keyset.Order{Name: "session_id", Fixed: true, Columns: []keyset.Column{{Type: keyset.Text}}}

var agentsByLastSeen = keyset.Order{Name: "last_seen", Columns: []keyset.Column{{Type: keyset.Integer}, {Type: keyset.Text, Descending: true}}}

type agentsPage struct {
	core.Page[core.AgentResponse] `dispatch:"private"`
	Next                          *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	ctx, seen, err := s.seenAgents(r.Context(), w, roster, query.Sort)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sessionIDs, next := keyset.Sort(*core.V2Page(r), seen, func(sessionID string) keyset.Place {
		if query.Sort.Field == agentsBySessionID.Name {
			return keyset.Place{keyset.TextValue(sessionID)}
		}
		return keyset.Place{keyset.IntegerValue(roster.LastSeen(sessionID)), keyset.TextValue(sessionID)}
	})
	rows, err := s.agentRows(ctx, roster, sessionIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, agentsPage{core.NewPage(rows, len(seen), query.PageQuery), next})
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
