package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "", Caller: callerRule{Kind: callerNone}, Versions: onlyV2,
		Sight: sightDeployment,
		Read:  s.declaredRead("GET /api/v1"),
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any of 1 or more) or an offset." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + routeIndexV2Docs + ".",
		Handler:     s.getRouteIndexV2,
		Resource:    "routes",
		Kind:        kindCollection,
		List:        listBounds{Whole: true},
		Query:       routeIndexV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: routeIndexV2{}},
		Refusals:    listRefusals(),
		RefusalForm: RefusalProblem,
	}
})
