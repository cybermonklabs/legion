package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/reports/{receipt}", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, Read: core.ReadNoHistory,
		Description: "Read the named receipt in its current state, including when a later report replaced a returned receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body as a handoff read does.",
		Handler: (&Server{Server: s}).getRunReport, Resource: "reports", Kind: routing.KindItem, Key: "{run}/{receipt}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.RunReportRead{}}, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			runReportNoSessionRefusal, legionkit.RunReportMissingRefusal,
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}},
		RefusalForm: routing.RefusalProblem,
	}
})
