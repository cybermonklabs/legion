package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPut,
	Pattern:    "/api/v1/issues/{key}/plans/{id}",
	Caller:     core.CallerRule{Kind: core.CallerIssuePlanForAPI, Record: "a plan record"},
	Sight:      core.SightPathForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerAttributesTaskPulls},
	Description: "Write the plan for one generation of the issue. The Legion daemon writes its plan at the start of work " +
		"and again at each version it takes. The source is owner, with artifact_id and version, or default, with neither. " +
		"Each task has a unique id, steps (role or role:key, with + between joined steps), and optional block_id, needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. Needs name other task ids. Attesters name {task, place}, " +
		"where place starts at 1. An empty list means none; an omitted needs or attesters list reads back as null. " +
		"A newer version replaces the plan; a write of the same version can fill missing attesters and block identities without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"A plan that lists tasks gives each task a role instead of steps. Before Dispatch records the issue's plan task, only the issue's proven " +
		"daemon selects it, naming no plan_attempt (403 ROLE_HOLDER_FORBIDDEN if it names one), and Dispatch refuses any other writer that the route's earlier checks admit with 403 STEP_WRITER. Once it records the plan task, only the task's current " +
		"holder can: the holding team's " +
		"proven daemon, relaying the current plan_attempt and architect_session, or that architect's own proven session in the holding " +
		"team's project. The holding team needs a proven current architect and, when it is this issue's own team, an active Legion issue; " +
		"a team of another issue needs its run's current plan grant on its own active issue. " +
		"After the record, a 409 STATE_STALE from the plan task's custody check means the custody that the write names or that " +
		"Dispatch read is not current, for example while the plan task has no current holder or when plan_attempt names another " +
		"attempt: read the plan task again before you retry. Its 403 ROLE_HOLDER_FORBIDDEN means the writer does not act for the plan " +
		"task's current holder, or that holder cannot write the plan now, for example when the issue's own daemon writes, with no " +
		"plan_attempt or the current one, while another project's team holds the plan task under the plan grant it recorded. " +
		"It may name the plan group, task placement and attestations, and archives for removed work. " +
		"A first plan of tasks in the owner-alone plan group must be a default plan that the issue's proven daemon writes: " +
		"once the route's other checks admit a write, any other is 403 ROLE_HOLDER_FORBIDDEN. " +
		"A plan that lists steps cannot replace the selected task plan. A 409 STATE_STALE from the graph check means the selected plan or " +
		"its task graph changed while the write was being selected: read the plan again. A write of a plan of tasks can also be 409 " +
		"STATE_STALE when evidence that it checks again changed while the write was being selected: the issue repository that a task's " +
		"pull request inherits, the head or branch of a task's pull request, or the issue that gets a removed task's notice. " +
		"For a plan that lists steps, the actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. An authorized Legion daemon must use a broker token with legion-status that proves its session. " +
		"A daemon from another project must use a token that also names its own project. " +
		"Among writers the route's earlier checks admit, Dispatch refuses any other writer of a plan that lists steps, including one whose credential lacks the required session proof, " +
		"with 403 STEP_WRITER, even when the plan is unchanged. " +
		"The project setting proven_sessions does not change this requirement. " +
		planEventText + " Returns the stored plan with 200. " +
		"Invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 return 400 PLAN_INPUT. " +
		"A plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 403 PROJECT_SCOPE: the writer's broker token names its project, and the write resolves to none.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putIssuePlan(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: core.PlanRecordInput{},
	},
})
