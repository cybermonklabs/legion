package runs

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var BindLaunch = routing.Declare(Operations, routing.Operation[BindLaunchInput, BindLaunchAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodPut,
		Path:        "/issues/{key}/runs/{run}/launches/{number}",
		Description: BindLaunchDescription,
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Resource:        "launches",
		Kind:            routing.KindItem,
		Key:             "{run}/{number}",
		Caller:          routing.Caller{Kind: routing.CallerReportDaemon},
		Sight:           routing.SightPath,
		FullMembersOnly: true,
		OutsideTeam:     routing.OutsideTeamOfRun,
		Scope:           routing.ScopeProject,
		ProjectOf:       routing.ProjectPathIssue,
		BodyLimit:       BindLaunchBodyLimit,
		NoRequestKey:    true,
		NoCommand:       "program-only:run-launch",
		Refusals:        BindLaunchRefusals(),
	},
})

// BindLaunchDescription is the text of the binding, which its public address states too.
const BindLaunchDescription = "Confirm a task launch as the attempt's executing daemon or bind a projected step run as the issue's daemon. " +
	"A task confirmation sends team_run and binding_id and records the attempt's placement. A later write can bind its worker session. " +
	"Dispatch uses the repository ID from default-branch preparation when available, then the issue project's recorded repository ID. It confirms pull IDs from recorded observations in that repository. " +
	"A launch with neither repository ID can use a complete observation of its named pull, provided no newer complete observation under that name identifies a different repository. A launch can proceed without IDs when the placement and its evidence leave them unknown. " +
	"A placement that supplies a pull ID alone waits for an observation of that ID and number, which can arrive under a renamed repository. " +
	"The report_write_route query marks a launch for durable report submission. Use reports-worker-key to require a task's session and worker key. A marked task confirmation returns reports. " +
	"A projected step run sends session, its positive start ordinal and binding_id. Launch numbers increase within a run. " +
	"A task confirmation can save the text of the task for the launch's worker, in task_text with the plan and the review inputs that it was written from. " +
	"Dispatch saves it only while the launch still has these inputs, and a saved text never changes: a later confirmation answers the saved text, also when it brings another one. " +
	"The task_text of each answer to a task confirmation is empty while the launch has no text. " +
	"A downgrade seal consumes its exact launch number. A task can confirm the next number once every preceding number is accounted for."

// BindLaunchBodyLimit bounds the body of the binding, which can hold the text of a task.
var BindLaunchBodyLimit = routing.BodyLimit{Bytes: 16 << 20, Code: apicode.RequestTooLarge, Message: "request body exceeds 16777216 bytes"}

// BindLaunchRefusals are those of the binding at each of its addresses.
func BindLaunchRefusals() []apicode.Refusal {
	return slices.Concat([]apicode.Refusal{
		undeclaredKey, issueMissing,
		{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
		reportInput, reportForbidden, noSessionProven, reportMissing,
		{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict},
		projectNotCovered,
		{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable},
		{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
		{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
	}, storedVersion)
}

// storedVersion are the refusals of a call that reads a stored version of a document.
var storedVersion = []apicode.Refusal{
	{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
	{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
	{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
}

type BindLaunchInput struct {
	routing.Chain
	Key              string `path:"key"`
	Run              string `path:"run"`
	Number           string `path:"number"`
	ReportWriteRoute string `query:"report_write_route" enum:"reports,reports-worker-key"`
	Body             report.Binding
}

type BindLaunchAnswer struct{ Body report.Confirmation }

var ReadTask = routing.Declare(Operations, routing.Operation[ReadTaskInput, ReadTaskAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/agents/{session_id}/task",
		Description: "Read the task of the session the path names, with that session's own proven credential: its issue, its key in the plan, " +
			"the attempt, the launch, the binding, the team's run and the text that the daemon saved when it confirmed the launch. " +
			"A launch is open while it may still work on its task and no report of it stands. " +
			"Any open launch whose text and inputs are ready answers 200, also when a newer launch was taken from the session: " +
			"of several, the one whose text the session read first, and else the one whose text was saved first. " +
			"So a repeat after a lost answer reads the same launch. " +
			"reported=<attempt>:<launch>, which can come more than once, leaves out a launch whose report is on its way, also one that was taken since. " +
			"It has no effect for a launch that is not the session's. " +
			"NO_TASK_READY says that no launch is open, or that none of the open ones is ready. " +
			"TASK_LAUNCH_TAKEN says that none is open and that the newest was taken from the session: it was retired, or its task was stopped, changed, released or given to another agent. " +
			"That answer names the launch in attempt and launch, beside code and error. " +
			"A launch on an issue that the session may not see is left out of all of this. " +
			"The first read of a launch records its time, which says only that the worker asked.",
	},
	Policy: routing.Policy{
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.LegionWorker}},
		Resource: "task",
		Kind:     routing.KindSingleton,
		Caller:   routing.Caller{Kind: routing.CallerReportSession},
		Sight:    routing.SightOwn,
		Read: routing.Read{Writes: routing.ReadWritesState, AsOf: routing.AsOfNoHistory,
			WriteNote: "The first read of a launch's text records its time in workflow_launch_task_texts.read_at."},
		Refusals: []apicode.Refusal{
			undeclaredKey, reportInput, reportForbidden, noSessionProven, issueMissing,
			{Condition: apicode.NoTaskIsReady, Code: apicode.NoTaskReady},
			{Condition: apicode.NewestLaunchTaken, Code: apicode.TaskLaunchTaken},
			projectNotCovered,
		},
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: TaskLaunchTaken{}}}},
})

type ReadTaskInput struct {
	routing.Chain
	Session  string   `path:"session_id"`
	Reported []string `query:"reported,explode"`
}

type ReadTaskAnswer struct{ Body report.AgentTask }

// TaskLaunchTaken is the refusal of a session whose newest launch was taken from it, with the launch.
type TaskLaunchTaken struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Attempt string `json:"attempt"`
	Launch  int64  `json:"launch"`
}
