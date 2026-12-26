package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/plans",
	Auth:    authAny,
	Sight:   sightPath,
	Description: fmt.Sprintf("Lists the project's done and closed issues, newest close first. since and until are RFC 3339 close-time bounds, inclusive and exclusive respectively. "+
		"planned_or_rated=true keeps issues with a recorded plan or retro rating. limit (1 to %d) caps the listed issues and adds total, the matching count, and finished_total, the count before planned_or_rated. "+
		projectPlanFields+" 400 INVALID_QUERY for an invalid window, planned_or_rated value or limit. 404 PROJECT_NOT_FOUND for a missing or hidden project.", projectPlansLimitMax),
	Handler:   (*server).listProjectPlans,
	Successor: successorIs(http.MethodGet, "/projects/{key}/plans"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.ProjectPlans{}, Params: projectPlansQuery{},
	},
})
