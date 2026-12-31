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
	position, err := query.Position()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	roster, sessionIDs, ok := s.seenAgents(w, r, query.Sort)
	if !ok {
		return
	}
	page := core.SessionPage(sessionIDs, position, func(sessionID string) string { return sessionID })
	rows, err := s.agentRows(r.Context(), roster, page.Items)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(rows, page.Total, core.PageQuery{Limit: page.Limit, Offset: page.Offset}))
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
