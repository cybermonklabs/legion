package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, an owned run with no plan, and a plan whose changes, or the values they replace, name an issue or a project the caller cannot see now, or whose run read one, return 404.",
		Handler:     (&Server{Server: s}).getGoingPlan, Resource: "plan", Kind: routing.KindSingleton,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		IDs: &routing.IDRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
	}
})
