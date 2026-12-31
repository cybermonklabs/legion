package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPut,
	Pattern:    "/api/v1/issues/{key}/plans/{id}",
	Caller:     core.CallerRule{Kind: core.CallerIssuePlanForAPI, Record: "a plan"},
	Sight:      core.SightPathForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerAttributesTaskPulls},
	Description: "Write the plan for one generation of the issue. The Legion daemon writes its plan at the start of work " +
		"and again at each version it takes. The source is owner, with artifact_id and version, or default, with neither. " +
		"In a positional plan, each task of the tasks array has a unique id and steps (role or role:key, with + between joined steps). " +
		"It can also have block_id, needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. A positional task's needs are ids of tasks in the same plan. Attesters name {task, place}, " +
		"where place starts at 1. An empty list means none; an omitted needs or attesters list reads back as null. " +
		"A newer version replaces the plan; a write of the same version can fill missing attesters and block identities without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"A task-form plan uses the same tasks array, but gives each task one role, and no steps or attesters. The proven daemon of the issue's project selects this plan. " +
		"It may name the plan group, task placement and attestations, and archives for removed work. " +
		"In a task-form plan, a task's needs name other tasks of the plan, selected tasks in other issues, or whole issues. " +
		"A task can keep a need into another issue that it holds in the selected plan. Dispatch adds a new need into another issue " +
		"only when the block schema it runs is 27 or later. The deployment must also confirm that every Dispatch process that serves this database runs block schema 25 or later. " +
		"Otherwise the write is 400 PLAN_INPUT. " +
		"A plan that lists steps cannot replace the selected task plan. A 409 STATE_STALE from the graph check means the selected plan or " +
		"its task graph changed while the write was being selected: read the plan again. " +
		dependencyConflictText +
		"The actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. A credential with no proven session and no person may name the issue project's daemon. " +
		"A person or a broker session without legion-status cannot write (403 STEP_WRITER). " +
		planEventText + " Returns the stored plan with 200. " +
		"Plan validation refuses invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 with 400 PLAN_INPUT. " +
		"A field of the wrong JSON type, such as a string in generation, returns 400 INVALID_JSON. " +
		"This route takes no text edit: once the caller check admits a request that names previous_version, it returns 400 PLAN_INPUT. " +
		"A task-form write with source default writes nothing if the issue's newest plan has source owner and the same or a later generation. " +
		"If no earlier step answers, it returns that plan with 200, under the plan's own id, or 400 PLAN_INPUT if it names transfers. " +
		"This check comes before Dispatch validates the plan record that it would store. " +
		"When Dispatch stores the plan, a plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 404 ISSUE_NOT_FOUND, once its rule admits the writer.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).putIssuePlan(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: core.PlanRecordInput{},
	},
})
