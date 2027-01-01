package inbox

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func (s *Server) askRouteReachReader(ctx context.Context, reads []InboxAskRead) func(*displaymodel.AskReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster core.RouteRoster
	loaded := false
	return func(reach *displaymodel.AskReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			shown := make([]core.RouteAndClaim, len(reads))
			for index := range reads {
				shown[index].Route = reads[index].Thread.Route
			}
			roster = s.RouteRosterOrUnknown(ctx, shown...)
			loaded = true
		}
		reach.IssueRouteReach = roster.Reach(reach.Route)
	}
}
