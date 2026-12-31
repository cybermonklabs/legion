package api

import (
	"context"
	"net/http"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	seen := func(ctx context.Context, tx store.Tx) (context.Context, error) { return core.SeenIssueV2(ctx, tx, r) }
	apiasks.Of(s.Server).AskRoutes().ListThreadsV2(w, r, r.PathValue("key"), seen, core.V2Query[askroutes.AskThreadsV2Query](r))
}
