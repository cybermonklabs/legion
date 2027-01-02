package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, OnRequestPool: true,
		OwnerRules:  []ownerrule.Rule{store.OwnerReadsIssueInheritance},
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, and an owned run with no plan return 404.",
		Handler:     (&Server{Server: s}).getGoingPlan, Resource: "plan", Kind: routing.KindSingleton,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		IDs: &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
	}
})
