package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/task-text", Caller: callerRule{Kind: callerReportSession}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Read the text of a task as the worker that its launch is bound to, with that worker's own credential. " +
			"The daemon saved the text when it confirmed the launch. " +
			"The launch must still be the one that may work on the task, and its inputs must be ready. " +
			"The first read records its time. Each later read answers the same text and the same time. " +
			"The recorded time says only that the worker asked: it proves neither that the text arrived nor that the worker started. " +
			"A launch with no saved text is TASK_TEXT_NOT_FOUND: its daemon sends the worker the text itself.",
		Handler: s.readTaskText, Resource: "task-text", Kind: kindSingleton,
		Shape: routeShape{Status: http.StatusOK, Response: report.TaskTextRead{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal, {Condition: apicode.TaskTextAbsent, Code: apicode.TaskTextMissing}},
	}
})
