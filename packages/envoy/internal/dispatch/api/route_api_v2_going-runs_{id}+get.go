package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Auth: authAny, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Read the caller's run. A missing run and another person's run both return 404.",
		Handler:     s.getGoingRun, Resource: "going-runs", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingrun.Run{}},
		OAuthScopes: v2PersonScope,
		IDs:         &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
