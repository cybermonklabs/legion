package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/broadcasts", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/broadcasts"),
		Description: "The broadcasts, which need the person scope, newest first, each " +
			"with recipients, how many sessions it reached, and replies, how many of them answered. Both count only the " +
			"recipients whose copy the caller may read, and a broadcast with none is left out. limit 1 " +
			"to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listBroadcastsV2,
		Resource: "broadcasts", Kind: routing.KindCollection, Key: "{id}",
		Query:       broadcastsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[broadcastSummary]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
