package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/plan", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "Select the plan that the issue runs. id is the plan's UUID. Each task of the plan has one role. " +
			"Until a take records the issue's plan task, only the proven daemon of the issue's project selects the plan. " +
			"After that, only the holder of the plan task does, through its team's proven daemon or its architect's own proven session. " +
			"An older version of the plan changes nothing: the answer is the plan as it stands. The same plan again changes nothing either. " +
			"cancellations and transfers say what becomes of a task that the new plan leaves out. " +
			"To select new text for an imported plan, send the selected plan's id, its version in previous_version, a higher version and an empty tasks list. " +
			"An edit that names another plan or version than the selected one is 409 RUN_REPORT_CONFLICT, and so is a write " +
			"during which the plan's dependencies changed: read the plan again.",
		Resource: "plan", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.NamedPlanInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.PlanRecord{}},
		Cases: core.Cases{"plan": {Entry: issuePlanRow(s), Path: map[string]string{"id": "id"}}},
	}
})
