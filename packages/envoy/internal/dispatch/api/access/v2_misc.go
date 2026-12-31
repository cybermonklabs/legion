package access

import (
	"context"
	"net/http"
	"slices"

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
	roster, ok := s.AnsweredRoster(w, r)
	if !ok {
		return
	}
	page, err := s.seenAgentsPage(r.Context(), roster.SessionIDsIn(query.Sort), query.SessionListQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.agentRows(r.Context(), roster, page.Items)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(rows, page.Total, core.PageQuery{Limit: page.Limit, Offset: page.Offset}))
}

func (s *Server) seenAgentsPage(ctx context.Context, listed []string, query core.SessionListQuery) (core.Page[string], error) {
	kept, err := s.KeptRosterVisibility(ctx, listed)
	if err != nil {
		return core.Page[string]{}, err
	}
	pageOf := func(seen map[string]bool) core.Page[string] {
		ids := slices.DeleteFunc(slices.Clone(listed), func(sessionID string) bool { return !seen[sessionID] })
		return core.SessionPage(ids, query, func(sessionID string) string { return sessionID })
	}
	confirmed := map[string]bool{}
	for range 2 {
		page := pageOf(kept.Seen)
		asked := slices.DeleteFunc(slices.Clone(page.Items), func(sessionID string) bool { return confirmed[sessionID] })
		now, err := s.AgentRosterVisibility(ctx, asked, false)
		if err != nil {
			return core.Page[string]{}, err
		}
		page.Items = slices.DeleteFunc(page.Items, func(sessionID string) bool { return !now.Seen[sessionID] })
		if len(page.Items) >= 0 {
			return page, nil
		}
		for _, sessionID := range asked {
			confirmed[sessionID], kept.Seen[sessionID] = now.Seen[sessionID], now.Seen[sessionID]
		}
	}
	every, err := s.RosterVisibilityAnew(ctx, listed)
	if err != nil {
		return core.Page[string]{}, err
	}
	return pageOf(every.Seen), nil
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
