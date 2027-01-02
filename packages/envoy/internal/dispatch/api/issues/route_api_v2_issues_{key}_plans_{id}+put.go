package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}", Caller: routing.Caller{Kind: routing.CallerIssuePlan, Record: "a plan record"}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OwnerRules: []ownerrule.Rule{store.OwnerAttributesTaskPulls, store.OwnerJudgesChecks},
		Description: "Select a task plan under the original issue. Each runnable task has one role. " +
			"Needs can name local tasks, selected tasks in other issues, or whole issues. " +
			legionkit.QualifiedNeedText +
			"A task's child_issue binds an existing child of the issue; for a plan selected from a document, it must match the child " +
			"that the document's task block names. " +
			"The taking daemon relays the current plan_attempt and the holder's proven architect_session. " +
			"A task's latest producing report can name a commit that is not yet delivered. To remove such a task, transfer its original " +
			"slot with transfers: [{task, binding}]. Or cancel it with cancellations: [{task, reason}] and a verified archive of that " +
			"commit in the reporting launch's repository. Without such a report, a cancellation can still record an optional verified " +
			"archive while the task's current producing attempt has no report and its latest launch is confirmed, bound to a worker " +
			"session and a placement. An older launch of that attempt does not count. Whenever that attempt's latest launch is so " +
			"confirmed, the archive must also be in that launch's repository. " +
			"An undelivered bound pull also needs an archive. The tag must reach both the recorded and current heads of that pull. " +
			"When there is no undelivered producing report, the archive must name an exact current bound head. " +
			"Each transfer names a task removed by the edit and its new binding, which keeps the original execution definition. " +
			"To select new text for an imported positional plan, write under the selected plan's id. Send the selected previous_version, " +
			"a higher version and an empty tasks list, with the selected plan's artifact_id, generation and plan_group, and source owner. " +
			"Task structure stays fixed. A text edit whose previous_version is below 1 or not below its version is 400 PLAN_INPUT. " +
			"Past that check, a text edit whose id, artifact_id, source, generation or plan_group differs from the selected " +
			"plan's is 409 RUN_REPORT_CONFLICT. This is also true when the id is another issue's plan, which an ordinary write " +
			"that Dispatch stores answers with 409 PLAN_OTHER_ISSUE. " +
			"A text edit's answer also lists the plan's live attempts (attempts), which its plan.recorded event omits. " +
			"Text edits check current plan custody on every delivery, including retries with an Idempotency-Key. " +
			"Like a task-form write, a text edit needs an active Legion issue while the issue's own team holds its plan task. " +
			"For an ordinary positional record, write the plan one run of the issue ran from. " +
			"source is owner, with the document artifact_id and the version " +
			"of it Legion took, or default, the default steps of an issue whose owner gave no plan or whose " +
			"experiment's group is default, with neither; each task's id is unique in the plan and " +
			"its steps are each a role or role:key, or such steps joined by + that run together (tester+reviewer), " +
			"each step at a place of its own, the role one a step record's role takes, since each run of the " +
			"step is a record of that role; its needs are the ids of the tasks of the plan it needs, [] for none, and " +
			"a task written without needs answers them null, as not recorded; its attesters are the steps of the plan " +
			"that attest its work, each {task, place}, the attesting task and the step's place in it from 1, [] for " +
			"none required, and a task written without attesters answers them null, as not recorded. An optional block_id " +
			"distinguishes different occurrences of the same task slug. A newer version replaces the plan. A write of the same " +
			"version can fill missing attesters and block identities without overwriting held values. The default plan counts as " +
			"version 0. The first write sets the generation. An unchanged body " +
			"answers the plan and writes nothing. The write records the plan under the given id. " +
			"Task-form plans give each task a role instead of steps. They may give task placement and attests, a plan_group, " +
			"and archives for removed work. " +
			"With tasks_from_document true, a null tasks, source owner, an artifact_id and its version, Dispatch reads the tasks from " +
			"the plan_task blocks of that version. A plan_role block there gives its role's type and model. A block under another task " +
			"is a detail of it, and a task that attests others without a role goes to a reviewer. 400 PLAN_INPUT names each task that " +
			"cannot run. " +
			"Before Dispatch records the issue's plan task, the issue's proven daemon can select this form. So can, through its own " +
			"proven session, the issue's current architect while the issue runs or, for an issue without an architect of its own, the " +
			"nearest architect above it. Either names no plan_attempt (403 RUN_REPORT_FORBIDDEN if it names one), and Dispatch refuses " +
			"any other writer that the route's earlier checks admit with 403 STEP_WRITER. Once it records the plan task, only the " +
			"task's current holder can: the holding team's proven daemon, relaying the current plan_attempt and architect_session, " +
			"or that architect's own proven session in the holding team's project, while the holding team's issue is an active " +
			"Legion issue with a proven current architect. After the record, a 409 RUN_REPORT_CONFLICT from the plan task's custody " +
			"check means the custody that the write names or that Dispatch read is not current, for example while the plan task " +
			"has no current holder or when plan_attempt names another attempt: read the plan task again before you retry. Its 403 " +
			"RUN_REPORT_FORBIDDEN means the writer does not act for the plan task's current holder, or that holder cannot write the " +
			"plan now, for example when another project's team holds the plan task and the issue's own daemon writes. " +
			"A new plan version selected under a held plan task must name each unfinished local implementation or joining task in another task's attests, even without a separate merge. " +
			"Dispatch returns 400 PLAN_INPUT and names any work with no check. The architect-only experiment is exempt. " +
			"An explicit cancellation of a running checker can remove the attestation for unchanged work. The merge still needs a qualifying pass. " +
			"To cancel all remaining tasks in an authored plan, send an empty tasks list and a cancellation with a reason for " +
			"each removed task. Use the selected plan's id and generation and a newer version of the same document. " +
			"The new document contains no plan_task blocks. Dispatch returns 409 RUN_REPORT_CONFLICT if the selected plan changed " +
			"while the cancellation was being written. " +
			"A positional plan cannot replace the selected task workflow: the issue's proven daemon that sends one gets 400 PLAN_INPUT, " +
			"and any other writer that the route's earlier checks admit gets 403 STEP_WRITER. " +
			"A 409 RUN_REPORT_CONFLICT from the graph check means the selected plan or its task graph changed while the write was " +
			"being selected: read the plan again. " +
			DependencyConflictText +
			"For a positional record, an authorized Legion daemon must use a broker token with legion-status that proves " +
			"its session. A daemon from another project must use a token that also names its own project. " +
			"A token that proves another session than the actor names is 403 ACTOR_SESSION_MISMATCH, as is an agent token without the scope person that names a Legion daemon's session or another person's. " +
			"Among writers the route's earlier checks admit, Dispatch refuses any other writer of a positional record, including one whose credential lacks the required " +
			"session proof, with 403 STEP_WRITER, even when the plan is unchanged. The project setting proven_sessions does not " +
			"change this requirement. " + planEventText + " While its Idempotency-Key is still held, a " +
			"cancellation sent again under that key with other bytes is 422 KEY_REUSED, before Dispatch reads the plan version's " +
			"receipt. Once the key has expired, such a write reaches the receipt, which compares the decoded body as above. " +
			"Answers 200 the plan as it stands after the write, artifact_id and version null for a default plan. " +
			planSourceDefaultText + planInputText +
			"A value that plan validation finds outside its form is 400 PLAN_INPUT naming the field. In a positional plan, this " +
			"includes a need or an attester that names no task of the plan, an attester's place below 1 and an attester named " +
			"twice. A step whose role a step record refuses is 400 PLAN_INPUT naming the step and its role. In an ordinary write " +
			"that Dispatch stores, an id whose plan is another issue's is 409 PLAN_OTHER_ISSUE. An issue that does not exist is " +
			"403 PROJECT_SCOPE: the writer's broker token names its project, and the write resolves to none.",
		Handler:  (&Server{Server: s}).putIssuePlanV2,
		Resource: "plans", Kind: routing.KindItem, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.PlanRecordInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.PlanRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		KeyedFor: func(r *http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{Unkeyed: true}, core.V2Body[core.PlanRecordInput](r).PreviousVersion != nil
		},
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredPlanEdit,
		IDs:                    &routing.IDRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
		Refusals: core.DocumentRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, stepWriterRefusal, daemonRecordProofRefusal,
			legionkit.RunReportForbiddenRefusal, legionkit.RunReportConflictRefusal, GraphMovedRefusal,
			{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
			{Condition: apicode.PlanOfAnotherIssue, Code: apicode.PlanOtherIssue},
		}...),
	}
})
