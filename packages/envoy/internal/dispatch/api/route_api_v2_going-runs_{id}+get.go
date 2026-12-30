package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:       sightOwn,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueEligibility},
		Description: "Read the caller's run, including its latest plan when it has one. A missing run and another person's run both return 404.",
		Handler:     s.getGoingRun, Resource: "going-runs", Kind: kindItem, Key: "{id}",
		Read: readNoHistory, Shape: routeShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &idRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
