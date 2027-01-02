package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, Read: core.ReadNoHistory,
		Description: "Check an exact confirmed task launch. The executing project daemon sends X-Dispatch-Task-Session, " +
			"X-Dispatch-Task-Team and X-Dispatch-Task-Binding together to check whether the worker may receive work. " +
			"The bound worker proves its own session and omits those headers when receiving notices about its launch. " +
			"task_text says when the text was saved and first read. Only the executing daemon with all three matching proofs receives the saved text.",
		Handler: (&Server{Server: s}).getTaskLaunch, Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: report.TaskLaunchQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskLaunchEligibility{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal},
	}
})
