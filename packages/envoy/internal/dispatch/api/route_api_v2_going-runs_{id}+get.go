package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		Description: "Read the caller's run, including its latest plan when it has one. A missing run and another person's run both return 404. The run's reply is left out while the caller cannot see an issue or a project that a tool result of the run, or of an earlier run in its conversation, named, and a stop reason that Dispatch did not write reads as a sentence that says Dispatch does not know the reason.",
		Handler:     s.getGoingRun, Resource: "going-runs", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
