package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOwnForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueEligibility, store.OwnerKeepsOwnRun},
		Description: "Read the caller's run, including its latest plan when it has one. A missing run and another person's run both return 404.",
		Handler:     (&server{Server: s}).getGoingRun, Resource: "going-runs", Kind: core.KindItemForAPI, Key: "{id}",
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingRunWithPlan{}},
		IDs:      &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal},
	}
})
