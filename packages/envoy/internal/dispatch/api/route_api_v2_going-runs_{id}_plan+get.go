package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Auth: authAny, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, and an owned run with no plan return 404.",
		Handler:     s.getGoingPlan, Resource: "plan", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routeAnswer{{Status: http.StatusNotFound}}},
		OAuthScopes: v2PersonScope,
		IDs:         &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
	}
})
