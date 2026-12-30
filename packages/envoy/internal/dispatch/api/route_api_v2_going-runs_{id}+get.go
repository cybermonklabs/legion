package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight: sightOwn,
		Description: "Read the caller's run, including its latest plan when it has one. reply holds every reply and question that Dispatch gave in the run, the oldest first, " +
			"or one fixed sentence when the caller can no longer see something that Dispatch read for the run. A missing run and another person's run both return 404.",
		Handler: s.getGoingRun, Resource: "going-runs", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
