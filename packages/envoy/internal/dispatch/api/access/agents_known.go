package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type knownSessions struct {
	Sessions []core.KnownSession `json:"sessions"`
}

func (s *Server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.KnownSessionsOf(r.Context(), r.URL.Query()["id"])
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
	sessions, err := s.KnownSessionsOf(r.Context(), query.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(sessions, query.PageQuery))
}
