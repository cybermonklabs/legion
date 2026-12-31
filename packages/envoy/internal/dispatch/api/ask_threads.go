package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	seen := func(ctx context.Context, tx store.Tx) (context.Context, error) {
		ctx, _, err := core.SeenIssueV2(ctx, tx, r)
		return ctx, err
	}
	s.askRoutes().ListThreadsV2(w, r, r.PathValue("key"), seen, core.V2Query[askroutes.AskThreadsV2Query](r))
}
