package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/plans/{id}",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Write one run's plan at the ID derived by Legion: {actor, generation, source, artifact_id?, version?, tasks: [{id, steps, needs?, attesters?}]}. " +
		"An authorized Legion daemon must use a broker token with legion-status that proves its session. A daemon from another project must use a token that also names its own project. " +
		"Dispatch refuses unauthorized writers and credentials without the required session proof with 403 STEP_WRITER, even when the plan is unchanged. The project setting proven_sessions does not change this requirement. " +
		"An owner plan names its document and version; a default plan names neither and counts as version 0. Task IDs are unique. Steps are role or role:key, and joined steps can run together (tester+reviewer). " +
		"needs lists task IDs, and attesters lists {task, place}, where place starts at 1. For either list, [] means none and omission is stored as not recorded and returned as null. " +
		"A newer version replaces source, artifact_id, version and tasks together. A write at the current version can fill in attesters when none are recorded. Other replays leave the plan unchanged. The generation is set by the first write. " +
		planEventText + " Returns the stored plan. Invalid input returns 400 PLAN_INPUT, a plan ID belonging to another issue returns 409 PLAN_OTHER_ISSUE, and an unknown issue returns 404 ISSUE_NOT_FOUND.",
	Handler:    (*server).putIssuePlan,
	Successor:  successorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass: scopeProject,
	ID:         &idRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: routeShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: planRecordInput{},
	},
})
