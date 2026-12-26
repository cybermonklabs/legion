package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/plans", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  declaredRead("GET /api/v1/projects/{key}/plans"),
		Description: "Lists the project's done and closed issues, newest close first. from and to are RFC 3339 close-time bounds, inclusive and exclusive respectively. " +
			"planned_or_rated=true keeps issues with a recorded plan or retro rating and total counts those issues. " +
			"limit (1 to 200, default 50) and offset page the list. " + projectPlanFields +
			" 400 INVALID_QUERY when from is not before to. 404 PROJECT_NOT_FOUND for a missing or hidden project.",
		Handler:  s.listProjectPlansV2,
		Resource: "plans", Kind: kindCollection, TimeFields: []string{"closed_at"},
		Query:    projectPlansV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[model.FinishedIssue]{}},
		Refusals: listRefusals(projectMissingRefusal),
	}
})
