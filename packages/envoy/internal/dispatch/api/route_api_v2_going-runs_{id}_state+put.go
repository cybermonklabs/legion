package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Set state to stopped on the caller's run and release its lease. An ended run is returned unchanged. " +
			"A repeat under the same Idempotency-Key answers the run as the caller reads it now.",
		Handler: s.stopMyGoingRun, Resource: "state", Kind: kindState,
		AuthorizeStoredSuccess: s.replayGoingStop,
		Body:                   requestBody{Kind: bodyStateUnion, Arms: map[string]any{"stopped": stopGoingRunStateInput{}}},
		Scope:                  scopeDeployment,
		Shape:                  routeShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:                    &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:               []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
