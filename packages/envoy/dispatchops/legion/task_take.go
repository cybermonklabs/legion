// Package legion declares the calls that Legion's daemon makes about the work of an issue. Package
// legion of internal/dispatch/api holds the handlers.
package legion

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("legion", routing.Policy{})

// Take gives a task to the team of the daemon that calls it. Its handler checks the values of the body,
// since Huma would answer each wrong one INVALID_INPUT in the place of the code that the daemon reads.
var Take = routing.Declare(Operations, routing.Operation[TakeInput, TakeAnswer]{
	Huma: huma.Operation{
		Method:           http.MethodPost,
		Path:             "/issues/{key}/tasks/{task}/take",
		Description:      "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. Repeating a custody take recovers its grant while current. Send return=true and retry together to return held work using its recorded failure evidence. Earlier receivers refuse the query before taking work. Repeating a return request recovers its recorded grant or refusal. Daemons sending Legion-Task-Return: grouped use explicit Returns. For other proven daemons, an ordinary take can also return settled failed work.",
		SkipValidateBody: true,
	},
	Policy: routing.Policy{
		Versions:        routing.OnlyInternal,
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Caller:          routing.Caller{Kind: routing.CallerReportDaemon},
		Sight:           routing.SightPath,
		FullMembersOnly: true,
		OutsideTeam:     routing.OutsideTeamOfTake,
		Scope:           routing.ScopeProject,
		ProjectOf:       routing.ProjectPathIssue,
		Resource:        "take",
		Kind:            routing.KindSingleton,
		Key:             "{task}",
		NoRequestKey:    true,
		NoCommand:       "program-only:task-workflow",
		Refusals: []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.RunReportInputInvalid, Code: apicode.RunReportInput},
			{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden},
			{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind},
			{Condition: apicode.RunReportAbsent, Code: apicode.RunReportMissing},
			{Condition: apicode.RunReportDoesNotStand, Code: apicode.RunReportConflict},
			{Condition: apicode.TaskNeedsFleetUnshared, Code: apicode.TaskTakeFleetBehind},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
			{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
		},
	},
})

// TakeInput is one take. ReturnMode says which returns of failed work the daemon sends by itself
// (report.GroupedTaskReturnMode), and Return that this take is one.
type TakeInput struct {
	routing.Chain
	Issue      string `path:"key"`
	Task       string `path:"task"`
	Return     bool   `query:"return"`
	ReturnMode string `header:"Legion-Task-Return"`
	Body       report.TaskTake
}

// TakeAnswer is the grant of the task.
type TakeAnswer struct{ Body report.TaskGrant }
