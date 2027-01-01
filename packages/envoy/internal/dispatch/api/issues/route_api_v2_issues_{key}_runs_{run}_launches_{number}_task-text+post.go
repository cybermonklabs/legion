package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/task-text", Caller: core.CallerRule{Kind: core.CallerReportSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Read the text of a task as the worker that its launch is bound to, with that worker's own credential. " +
			"The daemon saved the text when it confirmed the launch. " +
			"The launch must still be the one that may work on the task, and its inputs must be ready. " +
			"The first read records its time. Each later read answers the same text and the same time. " +
			"The recorded time says only that the worker asked: it proves neither that the text arrived nor that the worker started. " +
			"A launch with no saved text is TASK_TEXT_NOT_FOUND: its daemon sends the worker the text itself.",
		Handler: (&Server{Server: s}).readTaskText, Resource: "task-text", Kind: core.KindSingletonForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskTextRead{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, {Condition: apicode.TaskTextAbsent, Code: apicode.TaskTextMissing},
			core.ProjectNotCoveredRefusal},
	}
})
