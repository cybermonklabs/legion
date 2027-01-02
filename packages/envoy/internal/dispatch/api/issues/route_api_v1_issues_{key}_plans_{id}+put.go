package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/{key}/plans/{id}",
	Caller:  routing.Caller{Kind: routing.CallerIssuePlan, Record: "a plan record"},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules: []ownerrule.Rule{store.OwnerAttributesTaskPulls, store.OwnerJudgesChecks},
	Description: "Write the plan for one generation of the issue. " +
		"The source is owner, with artifact_id and version, or default, with neither. " +
		"In a positional plan, each task of the tasks array has a unique id and steps (role or role:key, with + between joined steps). " +
		"It can also have block_id, needs and attesters. " +
		"block_id distinguishes different occurrences of the same task slug. A positional task's needs are ids of tasks in the same plan. Attesters name {task, place}, " +
		"where place starts at 1. An empty list means none; an omitted needs or attesters list reads back as null. " +
		"A newer version replaces the plan; a write of the same version can fill missing attesters and block identities without overwriting held values. " +
		"A default plan counts as version 0. The first write sets the generation. An unchanged write appends nothing. " +
		"A task-form plan uses the same tasks array, but gives each task one role, and no steps or attesters. Before Dispatch records the issue's plan task, the issue's proven " +
		"daemon selects it, naming no plan_attempt (403 ROLE_HOLDER_FORBIDDEN if it names one). So does, through its own proven session, the issue's current architect while the issue runs " +
		"or, for an issue without an architect of its own, the nearest architect above it. Dispatch refuses any other writer that the route's earlier checks admit with 403 STEP_WRITER. Once it records the plan task, only the task's current " +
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
		"With tasks_from_document true, a null tasks, source owner, an artifact_id and its version, Dispatch reads the tasks from the plan_task blocks of that version. " +
		"In a task-form plan, a task's needs name other tasks of the plan, selected tasks in other issues, or whole issues. " +
		legionkit.QualifiedNeedText +
		"A first task-form plan in the owner-alone plan group must be a default plan that the issue's proven daemon writes: " +
		"once the route's other checks admit a write, any other is 403 ROLE_HOLDER_FORBIDDEN. " +
		"A plan that lists steps cannot replace the selected task plan. A 409 STATE_STALE from the graph check means the selected plan or " +
		"its task graph changed while the write was being selected: read the plan again. A write of a task-form plan can also be 409 " +
		"STATE_STALE when evidence that it checks again changed while the write was being selected: the issue repository that a task's " +
		"pull request inherits, the head or branch of a task's pull request, or the issue that gets a removed task's notice. " +
		DependencyConflictText +
		"For a plan that lists steps, the actor must be session legion-daemon:<PROJECT> of the issue's project, or a broker-proven session legion-daemon:<P> " +
		"of another project with legion-status. An authorized Legion daemon must use a broker token with legion-status that proves its session. " +
		"A daemon from another project must use a token that also names its own project. " +
		"A broker session without the scope person that names a writer other than itself is 403 ACTOR_SESSION_MISMATCH, as is an agent token without the scope person that names a Legion daemon's session or another person's. " +
		"Among writers the route's earlier checks admit, Dispatch refuses any other writer of a plan that lists steps, including one whose credential lacks the required session proof, " +
		"with 403 STEP_WRITER, even when the plan is unchanged. " +
		"The project setting proven_sessions does not change this requirement. " +
		planEventText + " Returns the stored plan with 200. " +
		"Plan validation refuses invalid fields, unknown needs or attesters, duplicate attesters and attester places below 1 with 400 PLAN_INPUT. " +
		planInputText +
		"This route takes no text edit: once the caller check admits a request that gives previous_version a value, it returns 400 PLAN_INPUT. " +
		"A null previous_version counts as absent. " +
		planSourceDefaultText +
		"When Dispatch stores the plan, a plan id already used on another issue returns 409 PLAN_OTHER_ISSUE. An unknown issue returns 403 PROJECT_SCOPE: the writer's broker token names its project, and the write resolves to none.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putIssuePlan(arg0, arg1)
	},
	GoingExempt: goingWriteLegionRecord,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/plans/{id}"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.PlanRecord{}, Request: core.PlanRecordInput{},
	},
})
