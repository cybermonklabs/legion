package asks

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) listIssueAskThreadsV2(w http.ResponseWriter, r *http.Request) {
	seen := func(ctx context.Context, tx store.Tx, key string) (context.Context, *model.Viewer, error) {
		ctx, err := access.SeenIssueV2(ctx, tx, core.StepPath{"key": key})
		if err != nil {
			return ctx, nil, err
		}
		viewer, err := s.RequestViewer(ctx)
		return ctx, &viewer, err
	}
	s.AskRoutes().ListThreadsV2(w, r, r.PathValue("key"), seen, core.V2Query[askroutes.AskThreadsV2Query](r))
}
