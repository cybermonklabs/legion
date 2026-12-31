package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	replay := core.ReplayRecovered(s, (&Server{Server: s}).replayRunReport)
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/reports", Caller: core.CallerRule{Kind: core.CallerReportSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Submit a report for a launch bound for durable reports and its binding_id under a required Idempotency-Key. " +
			"The worker's credential must prove the bound session. " +
			"Only the issue's own proven daemon supplies session, when forwarding that worker's report. " +
			"Send a summary and the verdict, commit, return_to and failed_tasks where the role calls for them. " +
			"A task may report its result pull request with the exact commit. " +
			"Send the original GitHub repository_id and pull_id together so Dispatch can confirm the pull before its attribution arrives. " +
			"If Dispatch cannot confirm the original identity, retry the same submission. " +
			"A planner, implementer, tester or reviewer must send its handoff in body as one JSON object written as text; other roles send no body. " +
			"Fields shown as Markdown, including summary and text entries in proof, obey the body limits and cannot contain an ask block. " +
			"Dispatch writes an accepted receipt, any handoff, and one workflow.report.accepted event together. " +
			"A closed task or retired task launch can submit authenticated historical evidence. A retired step launch cannot submit a fresh report. " +
			"An identical submission returns its original accepted or historical reply, including after the Idempotency-Key expires. " +
			"Read the named receipt for its current disposition. A step correction names the latest returned receipt for the same launch in after_receipt.",
		Handler: (&Server{Server: s}).putRunReport, Resource: "report", Kind: core.KindCollectionForAPI, Key: "{run}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.Submission{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		BodyLimit: handoffBodyLimit, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoCommand: "program-only:run-report",
		Replay: replay,
		KeyedFor: func(*http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{Replay: replay, ReplayBeforeClaim: (&Server{Server: s}).replayRunReportDecision}, true
		},
		AnswerHoldsSecret:   true,
		RequiresRequestKey:  true,
		NoWriteRecipients:   true,
		AuthorizeRequestKey: (&Server{Server: s}).authorizeRunReportKey,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, runReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable},
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
