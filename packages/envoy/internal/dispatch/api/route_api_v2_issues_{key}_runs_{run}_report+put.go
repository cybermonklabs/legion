package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report", Caller: callerRule{Kind: callerReportSession}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Submit a report for the current launch and its binding_id. The worker's credential must prove the bound session. " +
			"Only the issue's own proven daemon supplies session, when forwarding that worker's report. " +
			"Send a summary and the verdict, commit, return_to and failed_tasks where the role calls for them. " +
			"A planner, implementer, tester or reviewer must send its handoff in body as one JSON object written as text; other roles send no body. " +
			"Fields shown as Markdown, including text entries in proof, obey the body limits and cannot contain an ask block. " +
			"Dispatch writes the receipt, any handoff, and one workflow.report.accepted event together. An identical report returns the same receipt " +
			"even after the launch ends or the Idempotency-Key expires. An accepted or applied report cannot be replaced. " +
			"After a return, the current launch can submit a correction with after_receipt set to the returned receipt's ID.",
		Handler: s.putRunReport, Resource: "report", Kind: kindSingleton, Key: "{run}",
		Body: requestBody{Kind: bodyJSON, Type: report.Submission{}}, Shape: routeShape{Status: http.StatusOK, Response: report.Receipt{}},
		BodyLimit: handoffBodyLimit, Scope: scopeProject, ProjectOf: projectPathIssue, NoCommand: "program-only:run-report",
		Replay: replayRecovered(s, s.replayRunReport),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportNoSessionRefusal, runReportMissingRefusal, runReportConflictRefusal,
			valuePastBoundRefusal, bodyDecisionBlockRefusal},
		RefusalForm: RefusalProblem,
	}
})
