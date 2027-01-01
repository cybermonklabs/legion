package issues

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/plan", Caller: core.CallerRule{Kind: core.CallerIssuePlanForAPI, Record: "a plan"}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    core.SightPathForAPI, OwnerRules: []store.OwnerRule{store.OwnerAttributesTaskPulls},
		Description: "Select the plan that the issue runs. id is the plan's UUID. Each task of the plan has one role. " +
			"Until a take records the issue's plan task, only the proven daemon of the issue's project selects the plan. " +
			"After that, only the holder of the plan task does, through its team's proven daemon or its architect's own proven session. " +
			"An older version of the plan changes nothing: the answer is the plan as it stands. The same plan again changes nothing either. " +
			"cancellations and transfers say what becomes of a task that the new plan leaves out. " +
			"To select new text for an imported plan, send the selected plan's id, its version in previous_version, a higher version and an empty tasks list. " +
			"A plan whose tasks have steps and no role is 400 PLAN_INPUT. " +
			"An edit that names another plan or version than the selected one is 409 RUN_REPORT_CONFLICT, and so is a write " +
			"during which the plan's dependencies changed: read the plan again.",
		Handler:  (&Server{Server: s}).putTaskPlan,
		Resource: "plan", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.NamedPlanInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.PlanRecord{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		KeyedFor: func(r *http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{Unkeyed: true}, core.PlanBodyOf(r).PreviousVersion != nil
		},
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredPlanEdit,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, stepWriterRefusal,
			legionkit.RunReportForbiddenRefusal, legionkit.RunReportConflictRefusal, GraphMovedRefusal,
			{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
			{Condition: apicode.PlanOfAnotherIssue, Code: apicode.PlanOtherIssue},
			core.DocumentNewerContentRefusal, core.DocumentOutsideSchemaRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})

func (s *Server) putTaskPlan(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[core.NamedPlanInput](r)
	if textEdit, taskForm := body.PlanForm(body.StoreTasks()); !textEdit && !taskForm {
		core.WriteError(w, r, apicode.PlanInput, "the plan needs tasks that each have a role, or the edit of an imported plan's text")
		return
	}
	id := body.ID
	if parsed, err := uuid.Parse(id); err == nil {
		id = parsed.String()
	}
	s.putDecodedIssuePlan(w, r, id, body.PlanRecordInput)
}
