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
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, Read: core.ReadNoHistory,
		Description: "Check an exact confirmed task launch. The executing project daemon sends X-Dispatch-Task-Session, " +
			"X-Dispatch-Task-Team and X-Dispatch-Task-Binding together to check whether the worker may receive work. " +
			"The bound worker proves its own session and omits those headers when receiving notices about its launch. " +
			"task_text says when a text of the task was saved with the launch and when the worker first read it, without the text.",
		Handler: (&Server{Server: s}).getTaskLaunch, Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: report.TaskLaunchQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskLaunchEligibility{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal},
	}
})
