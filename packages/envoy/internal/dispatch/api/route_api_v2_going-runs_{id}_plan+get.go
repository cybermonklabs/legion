package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, an owned run with no plan, and a plan whose changes, or the values they replace, name an issue or a project the caller cannot see now, or whose run read one through a tool, return 404.",
		Handler:     s.getGoingPlan, Resource: "plan", Kind: kindSingleton,
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		IDs: &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
	}
})
