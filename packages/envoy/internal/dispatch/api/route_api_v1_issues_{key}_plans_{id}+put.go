package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/plans/{id}",
	Auth:    authAny,
	Description: "Write the plan for one generation of the issue. The Legion daemon writes its plan at the start of work " +
		"and again at each version it takes. The source is owner, with artifact_id and version, or default, with neither. " +
		"Each task has a unique id, steps (role or role:key, with + between joined steps), and optional block_id, needs, qualified_needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. Needs name task ids in this plan. " +
		"qualified_needs lists task references to other issues' plans, as dispatch://<KEY>/artifact/plan-md#b-<id>, omitted for none. " +
		"Attesters name {task, place}, where place starts at 1. An omitted needs or attesters list reads back as null, not an empty list. " +
		"A newer version replaces the plan; a write of the same version can fill missing task metadata without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"The actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. A credential with no proven session and no person may name the issue project's daemon. " +
		"A person or a broker session without legion-status cannot write (403 STEP_WRITER). " +
		"Returns the stored plan with 200, including for a closed issue, and appends no issue event. " +
		"Invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 return 400 PLAN_INPUT. " +
		"A plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 404 ISSUE_NOT_FOUND.",
	Handler:    (*server).putIssuePlan,
	Successor:  successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass: scopeProject,
	ID:         &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: planRecordInput{},
	},
})
