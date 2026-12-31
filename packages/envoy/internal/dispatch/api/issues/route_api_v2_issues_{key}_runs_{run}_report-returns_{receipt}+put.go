package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report-returns/{receipt}", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Return an accepted receipt as the issue's own proven daemon. Send a nonblank reason. The receipt stays readable, " +
			"and its launch can submit a correction only if still current. Repeating the same return is safe; it does not change the reason.",
		Handler: (&Server{Server: s}).putRunReportReturn, Resource: "report-returns", Kind: routing.KindItem, Key: "{run}/{receipt}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: runReportReturnInput{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal,
			core.RunReportInputRefusal, core.RunReportForbiddenRefusal, runReportNoSessionRefusal, core.RunReportMissingRefusal, core.RunReportConflictRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: routing.RefusalProblem,
	}
})
