package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/reports/{receipt}", Caller: core.CallerRule{Kind: core.CallerReportSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, Read: core.ReadNoHistory,
		Description: "Read the named receipt in its current state, including when a later report replaced a returned receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body as a handoff read does.",
		Handler: (&Server{Server: s}).getRunReport, Resource: "reports", Kind: core.KindItemForAPI, Key: "{run}/{receipt}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: runReportRead{}}, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.RunReportInputRefusal, core.RunReportForbiddenRefusal,
			runReportNoSessionRefusal, core.RunReportMissingRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: core.RefusalProblem,
	}
})
