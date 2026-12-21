package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/plan-updates", Auth: authAny, Versions: onlyV2,
		Resource: "plan-updates", Kind: kindCollection, Key: "{seq}", Read: readNoHistory,
		Description: "The issue's check-ins, newest first. Pass next_before as before to read the next page, or stop when it is null. limit accepts 1 to 200 and defaults to 50.",
		Handler:     s.listPlanUpdates,
		Query:       planCheckInQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: planCheckInPage{}},
		List:        listBounds{Default: defaultListLimit, Max: maxListLimit},
		NoCommand:   "The Plan view reads check-in history. `dispatch items` reads the latest check-in and current items.",
		Refusals:    listRefusals(issueMissingRefusal),
	}
})
