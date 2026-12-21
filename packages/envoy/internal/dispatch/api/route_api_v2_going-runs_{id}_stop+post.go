package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/going-runs/{id}/stop", Auth: authAny, Versions: onlyV2,
		Description: "Stop the caller's run and release its lease. An ended run is returned unchanged.",
		Handler:     s.stopMyGoingRun, Resource: "stop", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: goingrun.Run{}}, Scope: scopeDeployment,
		IDs:      &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
