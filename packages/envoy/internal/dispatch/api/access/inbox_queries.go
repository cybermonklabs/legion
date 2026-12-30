package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func (s *Server) askRouteReachReader(ctx context.Context) func(*core.AskReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster core.RouteRoster
	loaded := false
	return func(reach *core.AskReach) {
		if reach.Route == nil || atCut {
			return
		}
		if !loaded {
			roster = s.RouteRosterOrUnknown(ctx)
			loaded = true
		}
		reach.IssueRouteReach = roster.Reach(reach.Route)
	}
}
