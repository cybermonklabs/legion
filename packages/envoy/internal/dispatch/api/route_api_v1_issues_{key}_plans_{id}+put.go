package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const planTasksText = "Each task has a unique id. Its steps are roles or role:key, with + joining steps that run together. " +
	"Optional block_id identifies the task's document block, owner names a role, and part_of names another task in this plan. " +
	"issue names a child that runs its own workflow; only such a task can omit steps. " +
	"view names an inline child issue, requires owner, and cannot be combined with issue. " +
	"needs lists task ids in this plan. attesters lists {task, place} pairs, where the task is in this plan and place starts at 1. " +
	"An empty needs or attesters list means none; an omitted list reads back as null. " +
	"A newer version replaces the source, document, version and tasks. A write of the same version, source and document can " +
	"fill missing block IDs or attesters without overwriting other task data. A default plan counts as version 0. " +
	"The first write sets the generation."

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/plans/{id}",
	Auth:    authAny,
	Description: "Write the plan for one generation of the issue. The Legion daemon writes under the plan's UUID " +
		"at the start of work and again at each version it takes. The source is owner, with artifact_id and version, " +
		"or default, with neither. " + planTasksText + " The actor must be session legion-daemon:<PROJECT> of the issue's " +
		"project, or a broker-proven session legion-daemon:<P> of another project with legion-status. " +
		"A credential with no proven session and no person may name the issue project's daemon. " +
		"A person or a broker session without legion-status cannot write (403 STEP_WRITER). " + planEventText + " " +
		"Returns 200 with the stored plan. Invalid fields, unknown needs or attesters, duplicate attesters and " +
		"attester places below 1 return 400 PLAN_INPUT. A plan id already used on another issue returns " +
		"409 PLAN_OTHER_ISSUE. An unknown issue returns 404 ISSUE_NOT_FOUND.",
	Handler:    (*server).putIssuePlan,
	Successor:  successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass: scopeProject,
	ID:         &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: planRecordInput{},
	},
})
