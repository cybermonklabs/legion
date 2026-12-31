package access

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type knownSessions struct {
	Sessions []core.KnownSession `json:"sessions"`
}

func (s *Server) seenKnownSessionsOf(ctx context.Context, asked []string) ([]core.KnownSession, error) {
	known, err := s.KnownSessionsOf(ctx, asked)
	if err != nil || len(known) == 0 {
		return known, err
	}
	ids := make([]string, len(known))
	for index, session := range known {
		ids[index] = session.SessionID
	}
	visibility, err := s.AgentRosterVisibility(ctx, ids, false)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(known, func(session core.KnownSession) bool { return !visibility.Seen[session.SessionID] }), nil
}

func (s *Server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.seenKnownSessionsOf(r.Context(), r.URL.Query()["id"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, knownSessions{Sessions: sessions})
}

type knownSessionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	ID             []string `query:"id"`
}

func (s *Server) listKnownSessionsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[knownSessionsV2Query](r)
	sessions, err := s.seenKnownSessionsOf(r.Context(), query.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(sessions, query.PageQuery))
}
