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
		Method: http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report-applications/{receipt}", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Mark an accepted receipt applied after the issue's own proven daemon has applied it. Repeating an application gives the same receipt. " +
			"A cancelled launch or a returned receipt cannot be applied. This route does not change the step projection or advance the workflow.",
		Handler: (&Server{Server: s}).putRunReportApplication, Resource: "report-applications", Kind: core.KindItemForAPI, Key: "{run}/{receipt}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, NoRequestKey: true, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, runReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: core.RefusalProblem,
	}
})
