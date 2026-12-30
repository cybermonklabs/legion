package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func (s *server) hideInboxClaimants(ctx context.Context, reads []core.InboxAskRead) error {
	reaches := make([]*asks.Reach, len(reads))
	for index := range reads {
		reaches[index] = &reads[index].Thread.Reach
	}
	return core.HideClaimants(ctx, s.Deps.Store.Pool, reaches...)
}

func (s *server) askRouteReachReader(ctx context.Context) func(*displaymodel.AskReach) {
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
