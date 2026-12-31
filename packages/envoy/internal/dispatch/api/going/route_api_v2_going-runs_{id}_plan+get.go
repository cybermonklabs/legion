package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       core.SightOwnForAPI,
		Description: "Read the latest stored plan of the caller's run. A missing run, another person's run, an owned run with no plan, and a plan whose changes, or the values they replace, name an issue or a project the caller cannot see now, or whose run read one, return 404.",
		Handler:     (&Server{Server: s}).getGoingPlan, Resource: "plan", Kind: core.KindSingletonForAPI,
		Read: core.ReadNoHistory, Shape: core.RouteShape{Status: http.StatusOK, Response: goingplan.Plan{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		IDs: &core.IdRoute{Reason: "the handler reads the exact UUID for the run's owner only"},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingRunMissingRefusal,
			{Condition: apicode.GoingPlanMissing, Code: apicode.GoingPlanNotFound}},
		RefusalForm: core.RefusalProblem,
	}
})
