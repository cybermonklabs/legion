package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/reports", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionTool, core.LegionWorker, core.Launcher, core.LegionDaemon}, Method: http.MethodPost},
		Sight:    routing.SightPath,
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
		Recovery: core.RecoverableWrite[core.RunReportRecovery]{Write: (&Server{Server: s}).putRunReport, Replay: (&Server{Server: s}).replayRunReport, BeforeClaim: (&Server{Server: s}).replayRunReportDecision}.On(s),
		Resource: "report", Kind: routing.KindCollection, Key: "{run}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: report.Submission{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		BodyLimit: handoffBodyLimit, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoCommand: "program-only:run-report",
		AnswerHoldsSecret:   true,
		RequiresRequestKey:  true,
		NoWriteRecipients:   true,
		AuthorizeBeforeRun:  (&Server{Server: s}).authorizeRunReportKey,
		AuthorizeRequestKey: (&Server{Server: s}).authorizeRunReportKey,
<<<<<<< e93adcfc40880a160cb82980478787f29b3208a4
		Refusals: []apicode.Refusal{core.OwnerBusyRefusal, core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
=======
		KeepsDecision:       (&Server{Server: s}).keepsRunReportDecision,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
>>>>>>> 06aea8bb3c06785d100effcf2be14843bb78f53b
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal,
			{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable},
			core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal},
	}
})
