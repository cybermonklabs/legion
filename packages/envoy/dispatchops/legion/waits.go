package legion

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// DeclareWait declares a wait of an agent on a person's answer or on a job of its own. Its handler checks the
// values of the body, since Huma would answer each wrong one INVALID_INPUT in the place of the code that the
// programs read.
var DeclareWait = routing.Declare(Operations, routing.Operation[DeclareWaitInput, DeclareWaitAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/waits/{id}",
		Description: "Declare a wait on the named revision of an ask of this issue. The issue's current architect, " +
			"using its proven session, names the exact ask and revision. The first matching action or the optional deadline ends the wait. " +
			"A person can answer before registration. A retry must match the original declaration, including its deadline. " +
			"A daemon or the worker whose key is bound to the launch can declare a wait for an exact current task launch. " +
			"A worker supplies the wait UUID in Idempotency-Key and repeats the same body to recover the original reply. " +
			"Such a wait can say with own_job whether the agent waits for a background job of its own.",
		SkipValidateBody: true,
	},
	Policy: routing.Policy{
		Versions:     routing.OnlyInternal,
		Programs:     []routing.Program{routing.LegionTool, routing.LegionWorker, routing.Launcher, routing.LegionDaemon},
		Caller:       routing.Caller{Kind: routing.CallerWorkflowWaitSession},
		Sight:        routing.SightPath,
		Scope:        routing.ScopeProject,
		ProjectOf:    routing.ProjectPathIssue,
		Resource:     "waits",
		Kind:         routing.KindItem,
		Key:          "{id}",
		SharedKeysOf: "PUT /api/v2/issues/{key}/workflow/waits/{id}",
		NoCommand:    "program-only:workflow-wait",
		IDs:          &routing.IDRoute{Reason: "an exact issue wait UUID supplied by its architect, daemon or worker"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.AskMissing, Code: apicode.AskNotFound},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput},
			{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden},
			{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing},
			{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict},
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.WorkflowWaitNotOnPerson, Code: apicode.AskNotOpen},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	},
})

// DeclareWaitInput is one declaration, under the ID that its caller chose for the wait.
type DeclareWaitInput struct {
	routing.Chain
	Issue string `path:"key"`
	ID    string `path:"id"`
	Body  WaitDeclaration
}

// WaitDeclaration names what the agent waits for: a revision of an ask, or what TaskWait says.
type WaitDeclaration struct {
	AskID       string                      `json:"ask_id,omitempty" format:"uuid"`
	AskRevision int                         `json:"ask_revision,omitempty" minimum:"1"`
	Deadline    *time.Time                  `json:"deadline,omitempty"`
	TaskWait    *report.TaskWaitDeclaration `json:"task_wait,omitempty"`
}

// DeclareWaitAnswer is the wait as it stands. Body is a workflowstore.WorkflowWait, or the []byte of the JSON that
// a worker's own declaration was first answered with, which each repeat of it gets.
type DeclareWaitAnswer struct {
	routing.JSONOf[workflowstore.WorkflowWait]
	ContentType string `header:"Content-Type" hidden:"true"`
	Body        any
}
