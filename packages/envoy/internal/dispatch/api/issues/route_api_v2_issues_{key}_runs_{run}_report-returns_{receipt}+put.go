package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

var _ = core.DeclareRow(returnReportRow)

func returnReportRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report-returns/{receipt}", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Return an accepted receipt as the issue's own proven daemon. Send a nonblank reason. The receipt stays readable, " +
			"and its launch can submit a correction only if still current. Repeating the same return is safe; it does not change the reason.",
		Handler: (&Server{Server: s}).putRunReportReturn, Resource: "report-returns", Kind: core.KindItemForAPI, Key: "{run}/{receipt}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: runReportReturnInput{}}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoRequestKey: true, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, runReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: core.RefusalProblem,
	}
}
