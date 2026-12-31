package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	s.askRoutes().ListThreadsV2(w, r, r.PathValue("key"), core.SeenIssueV2, core.V2Query[askroutes.AskThreadsV2Query](r))
}
