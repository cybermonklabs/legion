package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	routing.WriteJSON(w, http.StatusOK, core.SessionPage(rows, query.SessionListQuery, func(row core.AgentResponse) string { return row.SessionID }))
}

type usersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listUsersV2(w http.ResponseWriter, r *http.Request) {
	users, err := s.signedInUsers(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}
