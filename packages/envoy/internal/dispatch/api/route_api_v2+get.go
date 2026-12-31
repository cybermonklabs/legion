package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "", Caller: core.CallerRule{Kind: core.CallerNoneForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI,
		Read:  s.DeclaredRead("GET /api/v1"),
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any of 1 or more) or an offset." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + routeIndexV2Docs + ".",
		Handler:     (&server{Server: s}).getRouteIndexV2,
		Resource:    "routes",
		Kind:        core.KindCollectionForAPI,
		List:        core.ListBoundsForAPI{Whole: true},
		Query:       routeIndexV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: routeIndexV2{}},
		Refusals:    core.ListRefusals(core.ServiceTokenOffRouteRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
