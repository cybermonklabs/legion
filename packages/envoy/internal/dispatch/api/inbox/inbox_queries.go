package inbox

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func (s *Server) askRouteReachReader(ctx context.Context) func(*displaymodel.AskReach) {
	_, atCut := asof.CutFrom(ctx)
	var roster core.RouteRoster
	loaded := false
	return func(reach *displaymodel.AskReach) {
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
