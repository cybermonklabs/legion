package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, and an owned run with no plan return 404.",
		Handler:     s.getGoingPlan, Resource: "plan", Kind: kindSingleton,
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		IDs: &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
	}
})
