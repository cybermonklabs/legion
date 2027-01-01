package asks

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *Server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	seen := func(ctx context.Context, tx store.Tx) (context.Context, error) { return access.SeenIssueV2(ctx, tx, r) }
	s.AskRoutes().ListThreadsV2(w, r, r.PathValue("key"), seen, core.V2Query[askroutes.AskThreadsV2Query](r))
}
