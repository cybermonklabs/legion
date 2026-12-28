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
		Description: "Submit a report for a launch and its binding_id. The worker's credential must prove the bound session. " +
			"Only the issue's own proven daemon supplies session, when forwarding that worker's report. " +
			"Send a summary and the verdict, commit, return_to and failed_tasks where the role calls for them. " +
			"A new report summary follows the item block limits and cannot contain an ask block. " +
			"A task may report its result pull request with the exact commit. " +
			"Send the original GitHub repository_id and pull_id together so Dispatch can confirm the pull before its attribution arrives. " +
			"If Dispatch cannot confirm the original identity, retry the same submission. " +
			"A planner, implementer, tester or reviewer must send its handoff in body as one JSON object written as text; other roles send no body. " +
			"Fields shown as Markdown, including text entries in proof, obey the body limits and cannot contain an ask block. " +
			"Dispatch writes an accepted receipt, any handoff, and one workflow.report.accepted event together. " +
			"A closed task or retired task launch can submit an authenticated historical report. A retired step launch cannot submit a fresh report. " +
			"An identical retry returns its original receipt in its current disposition. A correction names the latest returned receipt for the same launch in after_receipt.",
		Handler: s.putRunReport, Resource: "report", Kind: kindSingleton, Key: "{run}",
		Body: requestBody{Kind: bodyJSON, Type: report.Submission{}}, Shape: routeShape{Status: http.StatusOK, Response: report.Receipt{}},
		BodyLimit: handoffBodyLimit, Scope: scopeProject, ProjectOf: projectPathIssue, NoCommand: "program-only:run-report",
		Replay: replayRecovered(s, s.replayRunReport),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal,
			{Condition: apicode.RunReportPullUnproved, Code: apicode.RunReportPullIdentityUnavailable},
			valuePastBoundRefusal, bodyDecisionBlockRefusal},
	}
})
