package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Auth: authAny, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Set state to stopped on the caller's run and release its lease. An ended run is returned unchanged.",
		Handler:     s.stopMyGoingRun, Resource: "state", Kind: kindState,
		Body:        requestBody{Kind: bodyStateUnion, Arms: map[string]any{"stopped": stopGoingRunStateInput{}}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeDeployment,
		Shape:       routeShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:         &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		LoneCRs:     loneCRActQueryRule,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal, actSessionInputRefusal},
	}
})
