package api

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	seen := func(ctx context.Context, tx store.Tx) (context.Context, error) { return core.SeenIssueV2(ctx, tx, r) }
	s.askRoutes().ListThreadsV2(w, r, r.PathValue("key"), seen, core.V2Query[askroutes.AskThreadsV2Query](r))
}
