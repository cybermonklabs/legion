package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerDerivesIssueEvents, store.OwnerFiltersIssueKeys, store.OwnerHoldsWorkflowNode, store.OwnerRecordsIssueWrites, store.OwnerStatesDerivedGraph, store.OwnerStoresPullRequestHeads, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
	Method:     http.MethodPut,
	Pattern:    "/api/v1/issues/{key}/plans/{id}",
	Caller:     core.CallerRule{Kind: core.CallerIssuePlanForAPI, Record: "a plan"},
	Sight:      core.SightPathForAPI,
	Description: "Write the plan for one generation of the issue. The Legion daemon writes its plan at the start of work " +
		"and again at each version it takes. The source is owner, with artifact_id and version, or default, with neither. " +
		"Each task has a unique id, steps (role or role:key, with + between joined steps), and optional block_id, needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. Needs name other task ids. Attesters name {task, place}, " +
		"where place starts at 1. An empty list means none; an omitted needs or attesters list reads back as null. " +
		"A newer version replaces the plan; a write of the same version can fill missing attesters and block identities without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"A plan that lists tasks gives each task a role instead of steps. The proven daemon of the issue's project selects this plan. " +
		"It may name the plan group, task placement and attestations, and archives for removed work. " +
		"A plan that lists steps cannot replace the selected task plan. A dependency graph that changed during selection must be read again. " +
		"The actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. A credential with no proven session and no person may name the issue project's daemon. " +
		"A person or a broker session without legion-status cannot write (403 STEP_WRITER). " +
		planEventText + " Returns the stored plan with 200. " +
		"Invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 return 400 PLAN_INPUT. " +
		"A plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 404 ISSUE_NOT_FOUND, once its rule admits the writer.",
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
