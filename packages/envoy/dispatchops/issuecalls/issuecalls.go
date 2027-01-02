// Package issuecalls declares the calls about one issue that only Dispatch's own programs make.
package issuecalls

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const reportRequestBytes = 6*contracts.DispatchHandoffBodyMax + 4<<10

// Operations is the module's set.
var Operations = routing.NewSet("issuecalls", routing.Policy{Versions: routing.OnlyInternal})

// Workflow is the read of everything that the workflow knows about one issue.
var Workflow = routing.Declare(Operations, routing.Operation[WorkflowInput, WorkflowAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/workflow",
		Description: "Read one issue's selected plan, current custody, attempts, launches, report evidence, " +
			"applicable check states, recorded delivery, open failure rounds, approval basis and exact asks and waits in one database snapshot. " +
			"A task's ready field describes a new take. Its launch_ready field tells the holder whether the current attempt still meets the input requirements for confirmation at the returned readiness revision. " +
			"A historical run that an agent of a private project recorded is left out of the attempts for a caller who cannot see that project, and step.attempt counts the runs that are left. " +
			"The authenticated person or proven session sees only the notices it can receive.",
	},
	Policy: routing.Policy{
		Programs: []routing.Program{routing.LegionDaemon, routing.LegionTool},
		Resource: "workflow", Kind: routing.KindSingleton,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     core.ReadNoHistory,
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal)...),
	},
})

// WorkflowInput names the issue, and how its caller returns a task.
type WorkflowInput struct {
	Key        string `path:"key"`
	TaskReturn string `header:"Legion-Task-Return" doc:"grouped says that the caller returns a task with an explicit Return. For any other proven daemon, ready can also offer settled failed work for an ordinary take."`
}

// WorkflowAnswer is the issue's workflow.
type WorkflowAnswer struct {
	Vary []string `header:"Vary" doc:"The request headers that the answer depends on."`
	Body legionkit.IssueWorkflowSnapshot
}

// Report is the write of a run's report. It keeps its decision under the request's key, where a repeat finds it at
// either address.
var Report = routing.Declare(Operations, routing.Operation[ReportInput, ReportAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/runs/{run}/reports",
		Description: "Submit a report for a launch bound for durable reports and its binding_id under a required Idempotency-Key. " +
			"The worker's credential must prove the bound session. " +
			"Only the issue's own proven daemon supplies session, when forwarding that worker's report. " +
			"Send a summary and the verdict, commit, return_to and failed_tasks where the role calls for them. " +
			"A task may report a result pull request with the exact commit. Include repository_id and pull_id together. A producing task must include both if its launch named no repository. " +
			"Dispatch matches observations under any recorded name when the launch, earlier evidence, or the issue project's record establishes the repository ID. If the launch named no repository, the submitted repository_id establishes the match. " +
			"If a named launch has no established repository ID, a complete observation under that name can confirm its pull. A newer complete observation under the name from another repository keeps the report pending. After a rename, a new launch can name the current repository. " +
			"A report that requires an observation stays pending until Dispatch records it. Once the repository ID is known, only observations from that repository confirm the report. Retry the same submission once Dispatch has the missing evidence. " +
			"Other tasks can report a pull request without a complete observation. Dispatch refuses conflicting pull IDs within the selected repository. A receipt with confirmed IDs can be accepted while the pull request still awaits attribution to this issue. " +
			"A planner, implementer, tester or reviewer must send its handoff in body as one JSON object written as text; other roles send no body. " +
			"Fields shown as Markdown, including summary and text entries in proof, obey the body limits and cannot contain an ask block. " +
			"Dispatch writes an accepted receipt, any handoff, and one workflow.report.accepted event together. " +
			"A closed task or retired task launch can submit authenticated historical evidence. A retired step launch cannot submit a fresh report. " +
			"A failing report from a retired launch of a generated or converted merger meets the merger's return rule as a live one does, so Dispatch refuses it with 409 RUN_REPORT_CONFLICT when no required check failed and no merge conflict stands at the pull request's head. " +
			"An identical submission returns its original accepted or historical reply, including after the Idempotency-Key expires. " +
			"Read the named receipt for its current disposition. A step correction names the latest returned receipt for the same launch in after_receipt.",
	},
	Policy: routing.Policy{
		Programs: []routing.Program{routing.LegionTool, routing.LegionWorker, routing.Launcher, routing.LegionDaemon},
		Resource: "report", Kind: routing.KindCollection, Key: "{run}",
		Caller:    routing.Caller{Kind: routing.CallerReportSession},
		Sight:     routing.SightPath,
		Scope:     routing.ScopeProject,
		ProjectOf: routing.ProjectPathIssue,
		BodyLimit: routing.BodyLimit{
			Bytes: reportRequestBytes, Code: apicode.CapExceededTooLarge,
			Message: fmt.Sprintf("request body exceeds %d bytes: a handoff body is at most %d bytes", reportRequestBytes, contracts.DispatchHandoffBodyMax),
		},
		NoCommand:          "program-only:run-report",
		AnswerHoldsSecret:  true,
		RequiresRequestKey: true,
		SharedKeysOf:       "PUT /api/v2/issues/{key}/runs/{run}/reports",
		NoWriteRecipients:  true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, core.ProjectNotCoveredRefusal,
			{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable},
			core.ValuePastBoundRefusal,
			{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody},
		},
	},
})

// ReportInput is the report of the run that the path names.
type ReportInput struct {
	Key  string `path:"key"`
	Run  string `path:"run"`
	Body report.Submission
}

// ReportAnswer is the receipt of an accepted or a historical report.
type ReportAnswer struct{ Body report.Receipt }
