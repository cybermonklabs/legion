package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/report", Caller: core.CallerRule{Kind: core.CallerReportSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "Read the run's newest accepted, returned or applied receipt if one exists, or its newest historical receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. A run with no report answers 404.",
		Handler: (&Server{Server: s}).getRunReport, Resource: "report", Kind: core.KindSingletonForAPI, Key: "{run}",
		Shape:     core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.RunReportInputRefusal, core.RunReportForbiddenRefusal,
			runReportNoSessionRefusal, core.RunReportMissingRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: core.RefusalProblem,
	}
})
