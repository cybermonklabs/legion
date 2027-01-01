package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/launches/{number}/task-text", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Read the text of a task as the worker that its launch is bound to, with that worker's own credential. " +
			"The daemon saved the text when it confirmed the launch. " +
			"The launch must still be the one that may work on the task, and its inputs must be ready. " +
			"The first read records its time. Each later read answers the same text and the same time. " +
			"The recorded time says only that the worker asked: it proves neither that the text arrived nor that the worker started. " +
			"A launch with no saved text is TASK_TEXT_NOT_FOUND: its daemon sends the worker the text itself.",
		Handler: (&Server{Server: s}).readTaskText, Resource: "task-text", Kind: routing.KindSingleton,
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskTextRead{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, {Condition: apicode.TaskTextAbsent, Code: apicode.TaskTextMissing},
			core.ProjectNotCoveredRefusal},
	}
})
