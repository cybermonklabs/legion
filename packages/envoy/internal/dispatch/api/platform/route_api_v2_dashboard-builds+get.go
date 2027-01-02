package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/dashboard-builds", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  s.DeclaredRead("GET /api/v1/dashboard/builds"),
		Description: "Which dashboard builds are served: entry the entry chunk " +
			"(/assets/index-*.js) of a build some live server process serves, sorted, and serving whether it is the " +
			"one this process serves. The build-list check offers a reload when total is 1 and the entry differs from " +
			"the tab's own. An unmarked POST /api/v1/issues/{key}/messages from another tagged entry remains eligible " +
			"during server overlap and the ten-minute grace after the fleet settles. Use limit 1 to 200 (default 50) " +
			"and offset; {items, total, limit, offset}.",
		Handler:  (&Server{Server: s}).listDashboardBuildsV2,
		Resource: "dashboard-builds", Kind: routing.KindCollection,
		Query:    dashboardBuildsV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[dashboardBuildV2]{}},
		Refusals: core.ListRefusals(),
	}
})
