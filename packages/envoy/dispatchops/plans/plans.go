// Package plans declares the write of an issue's plan: the plan of tasks that an issue runs, and the record of a
// plan whose tasks are steps in order. Package issues of internal/dispatch/api holds the handler
// (PlanOperations), and package workflowstore the statements.
package plans

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("plans", routing.Policy{})

// Write leaves the values of a body to its handler, which refuses one outside its form with the code that
// the daemon reads: Huma's own check would answer each INVALID_INPUT.
var Write = routing.Declare(Operations, routing.Operation[WriteInput, WriteAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut, Path: "/issues/{key}/plans/{id}", SkipValidateBody: true,
		Description: "Select a task plan under the original issue. Each runnable task has one role. Needs can name local tasks, " +
			"selected tasks in other issues, or whole issues. " +
			QualifiedNeedText +
			"A task's child_issue binds the existing child named in the plan document. The taking daemon relays the current " +
			"plan_attempt and the holder's proven architect_session. A task's latest producing report can name a commit that " +
			"is not yet delivered. To remove such a task, transfer its original slot with transfers: [{task, binding}]. Or " +
			"cancel it with cancellations: [{task, reason}] and a verified archive of that commit in the reporting launch's " +
			"repository. Without such a report, a cancellation can still record an optional verified archive while the " +
			"task's current producing attempt has no report and its latest launch is confirmed, bound to a worker session " +
			"and a placement. An older launch of that attempt does not count. Whenever that attempt's latest launch is so " +
			"confirmed, the archive must also be in that launch's repository. An undelivered bound pull also needs an " +
			"archive. The tag must reach both the recorded and current heads of that pull. When there is no undelivered " +
			"producing report, the archive must name an exact current bound head. Each transfer names a task removed by the " +
			"edit and its new binding, which keeps the original execution definition. To select new text for an imported " +
			"positional plan, write under the selected plan's id. Send the selected previous_version, a higher version and " +
			"an empty tasks list, with the selected plan's artifact_id, generation and plan_group, and source owner. Task " +
			"structure stays fixed. A text edit whose previous_version is below 1 or not below its version is 400 " +
			"PLAN_INPUT. Past that check, a text edit whose id, artifact_id, source, generation or plan_group differs from " +
			"the selected plan's is 409 RUN_REPORT_CONFLICT. This is also true when the id is another issue's plan, which an " +
			"ordinary write that Dispatch stores answers with 409 PLAN_OTHER_ISSUE. A text edit's answer also lists the " +
			"plan's live attempts (attempts), which its plan.recorded event omits. Text edits check current plan custody on " +
			"every delivery, including retries with an Idempotency-Key. Like a task-form write, a text edit needs an active " +
			"Legion issue while the issue's own team holds its plan task. For an ordinary positional record, write the plan " +
			"one run of the issue ran from; a bearer without a proven session names its session in actor. source is owner, " +
			"with the document artifact_id and the version of it Legion took, or default, the default steps of an issue " +
			"whose owner gave no plan or whose experiment's group is default, with neither; each task's id is unique in the " +
			"plan and its steps are each a role or role:key, or such steps joined by + that run together (tester+reviewer), " +
			"each step at a place of its own, the role one a step record's role takes, since each run of the step is a " +
			"record of that role; its needs are the ids of the tasks of the plan it needs, [] for none, and a task written " +
			"without needs answers them null, as not recorded; its attesters are the steps of the plan that attest its work, " +
			"each {task, place}, the attesting task and the step's place in it from 1, [] for none required, and a task " +
			"written without attesters answers them null, as not recorded. An optional block_id distinguishes different " +
			"occurrences of the same task slug. A newer version replaces the plan. A write of the same version can fill " +
			"missing attesters and block identities without overwriting held values. The default plan counts as version 0. " +
			"The first write sets the generation. An unchanged body answers the plan and writes nothing. The write records " +
			"the plan under the given id. Task-form plans give each task a role instead of steps. They may give task " +
			"placement and attests, a plan_group, and archives for removed work. " +
			"With tasks_from_document true, a null tasks, source owner, an artifact_id and its version, Dispatch reads the " +
			"tasks from the plan_task blocks of that version. A plan_role block there gives its role's type and model. A " +
			"block under another task is a detail of it, and a task that attests others without a role goes to a reviewer. " +
			"400 PLAN_INPUT names each task that cannot run. Until a take records the issue's plan task, the proven daemon " +
			"of the issue's project can select this form. So can, through its own proven session, the issue's current " +
			"architect while the issue runs or, for an issue without an architect of its own, the nearest architect above " +
			"it. After that, only the plan task's current " +
			"holder can, through its team's proven daemon or its architect's own proven session. A new plan version selected " +
			"under a held plan task must name each unfinished local implementation or joining task in another task's " +
			"attests, even without a separate merge. Dispatch returns 400 PLAN_INPUT and names any work with no check. The " +
			"architect-only experiment is exempt. An explicit cancellation of a running checker can remove the attestation " +
			"for unchanged work. The merge still needs a qualifying pass. To cancel all remaining tasks in an authored plan, " +
			"send an empty tasks list and a cancellation with a reason for each removed task. Use the selected plan's id and " +
			"generation and a newer version of the same document. The new document contains no plan_task blocks. Dispatch " +
			"returns 409 RUN_REPORT_CONFLICT if the selected plan changed while the cancellation was being written. A " +
			"positional plan cannot replace the selected task workflow (400 PLAN_INPUT). If dependencies changed during " +
			"selection, read them again (409 RUN_REPORT_CONFLICT). " +
			DependencyConflictText +
			"For a positional record, the actor must be session legion-daemon:<PROJECT> of the issue's project, or session " +
			"legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P and proves that " +
			"session (403 STEP_WRITER otherwise, or 403 ACTOR_SESSION_MISMATCH where the token proves another session). " +
			"Before the airlock a bearer caller names its own session, so a caller whose credential proves no session and " +
			"acts for no person, such as the shared token, can name the session of the issue's project's daemon; a " +
			"credential that acts for a person, a sign-in, a personal agent token or a broker token that holds person, is " +
			"refused whatever session it names, with 403 ACTOR_SESSION_MISMATCH where an agent token without the scope " +
			"person names a Legion daemon's session or another person's, and with 403 STEP_WRITER otherwise. A broker token " +
			"that proves the session of the issue's project's daemon writes only while it holds legion-status. " +
			PlanEventText +
			" While its Idempotency-Key is still held, a cancellation sent again under that key with other bytes is 422 " +
			"KEY_REUSED, before Dispatch reads the plan version's receipt. Once the key has expired, such a write reaches " +
			"the receipt, which compares the decoded body as above. Answers 200 the plan as it stands after the write, " +
			"artifact_id and version null for a default plan. " +
			PlanSourceDefaultText +
			PlanInputText(apicode.InvalidInput.Name()) +
			"A value that plan validation finds outside its form is 400 PLAN_INPUT naming the field. In a positional plan, " +
			"this includes a need or an attester that names no task of the plan, an attester's place below 1 and an attester " +
			"named twice. A step whose role a step record refuses is 400 PLAN_INPUT naming the step and its role. In an " +
			"ordinary write that Dispatch stores, an id whose plan is another issue's is 409 PLAN_OTHER_ISSUE. An issue that " +
			"does not exist is 404 ISSUE_NOT_FOUND, once its rule admits the writer.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerIssuePlan, Record: "a plan"},
		Sight:    routing.SightPath, FullMembersOnly: true,
		OwnerRules: []ownerrule.Rule{ownerrule.AttributesPullRequests, ownerrule.JudgesChecks, ownerrule.StoresPullRequestHeads},
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Resource: "plans", Kind: routing.KindItem, Key: "{id}",
		IDs: &routing.IDRoute{Reason: "a plan id: the uuid the Legion daemon derives for the plan of one run of an issue"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter},
			{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden},
			{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict},
			{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict},
			{Condition: apicode.PlanInputInvalid, Code: apicode.PlanInput},
			{Condition: apicode.PlanOfAnotherIssue, Code: apicode.PlanOtherIssue},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
		},
	},
})

type WriteInput struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  PlanRecordInput
}

type WriteAnswer struct{ Body model.PlanRecord }

type PlanRecordInput struct {
	Actor *model.Actor `json:"actor"`
	report.PlanWrite
}

// QualifiedNeedReaderFloor is the lowest block schema whose processes read the needs of a plan into other
// issues beside the links between issues (package legionkit, qualified_need_fleet.go).
const QualifiedNeedReaderFloor = 25

// QualifiedNeedText says when a plan write adds a need into another issue. The build's own gate,
// pmdoc.CanIntroduceQualifiedPlanNeed, compares the block schema it runs with the
// issue_tree_creatable_since that blocks.json gives plan_task needs. That number moves, so the text does
// not name it.
var QualifiedNeedText = fmt.Sprintf("A task can keep a need into another issue that it holds in the selected plan. "+
	"Dispatch adds a new need into another issue, of a task or of a whole issue, only when the block schema it runs "+
	"lets it write one. The deployment must also confirm that every Dispatch process that serves this database runs "+
	"block schema %d or later. Otherwise the write is 400 PLAN_INPUT. ", QualifiedNeedReaderFloor)

// DependencyConflictText says how a write of parents or dependencies ends that other writes keep
// overtaking.
const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

// PlanEventText says what a plan write appends and publishes, and when a write sent again answers what the
// first did.
const PlanEventText = "A closed issue takes a write too. But while the issue's own team holds its plan task, a task-form " +
	"write needs an active Legion issue. A write that sets a field appends one plan.recorded, " +
	"carrying the stored plan and changed, the fields that write set. A write at the version the " +
	"plan holds that fills missing attesters or block identities sets version and tasks. A write that sets no " +
	"field, or one sent again, appends none. A task's fixes_defect names a defect report UUID recorded on the issue. " +
	"An optional cancellations array gives each removed task's id and reason. A cancellation or transfer write that " +
	"selects a new plan version saves its answer as that version's receipt. Dispatch checks the writer's current plan " +
	"authority before it reads that receipt: a writer that no longer holds that authority is refused before Dispatch " +
	"compares the bodies. After that check, the same write sent again answers its first plan record. When a task-form " +
	"write for that plan id and version reaches the receipt, Dispatch compares its decoded body, actor aside, not its " +
	"bytes. A different body is 400 PLAN_INPUT. " +
	"The event is published on " +
	"notifications.dispatch.record.<PROJECT>.<KEY>.plan.recorded, with issue_key and project in the event: no issue " +
	"owns it, so no issue event list holds it and it does not move the issue's sequence. The event is quiet: its " +
	"notify flag is false. The outbox still uses it to wake the issue and the issues that depend on it. The same " +
	"write can also append events that an issue owns. For example, a message.created can tell the current " +
	"architect that a cancelled task's pull request is still open. Such an event moves that issue's sequence."

// PlanSourceDefaultText says how a task-form write with source default is answered once the issue's
// newest plan has source owner.
const PlanSourceDefaultText = "A task-form write with source default writes nothing if the issue's newest plan has source " +
	"owner and the same or a later generation, unless the write passes over that plan. It passes over an owner plan of " +
	"tasks whose plan_group is owner or unset when the proven daemon of the issue's project writes plan_group default, " +
	"with passes_over_version set to that plan's version and generation set to that plan's generation, while the issue " +
	"has no task attempt and no recorded step. The default plan it writes then becomes the issue's newest plan. " +
	"Otherwise, if no earlier step answers, it answers 200 with that plan, under the " +
	"plan's own id, or 400 PLAN_INPUT if it names transfers. This check comes before Dispatch validates the plan record " +
	"that it would store. "

// PlanInputText says what the validation of a plan (workflowstore.PlanWrite) refuses of the id and of a
// null, and that unreadable is the code of a body that does not decode. encoding/json decodes a null as an
// absent value.
func PlanInputText(unreadable string) string {
	return "The id must be a UUID: plan validation refuses any other id with 400 PLAN_INPUT. A body that does not decode, " +
		"such as one with a string in generation, is 400 " +
		unreadable +
		". A null decodes as an absent value, so plan validation refuses a null source with 400 PLAN_INPUT. "
}
