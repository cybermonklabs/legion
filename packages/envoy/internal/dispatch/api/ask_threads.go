package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	owner := s.askIssue(r)
	owner.Held = func(b *pgx.Batch) error { return queueIssueHeldV2(r.Context(), b, r.PathValue("key")) }
	s.askRoutes().ListThreadsV2(w, r, owner, core.V2Query[askroutes.AskThreadsV2Query](r))
}
