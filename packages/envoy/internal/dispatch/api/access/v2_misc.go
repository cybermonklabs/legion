package access

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type agentsV2Query struct {
	core.SessionListQuery `dispatch:"private"`
	Include               []string `query:"include,comma" enum:"works_on"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	if err := query.CheckPosition(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, roster, ok := s.agentRows(w, r)
	if !ok {
		return
	}
	page := core.SessionPage(rows, query.SessionListQuery, func(row core.AgentResponse) string { return row.SessionID })
	if slices.Contains(query.Include, "works_on") {
		if err := s.addWorksOn(r.Context(), roster, page.Items); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, page)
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
	core.WriteJSON(w, http.StatusOK, core.PageOf(users, core.V2Query[usersV2Query](r).PageQuery))
}
