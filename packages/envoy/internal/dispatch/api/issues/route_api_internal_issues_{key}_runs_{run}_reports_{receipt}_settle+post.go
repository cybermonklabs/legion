package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/runs/{run}/reports/{receipt}/settle", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "Say what became of an accepted report, as the proven daemon that executes the run. applied marks a report that the daemon has applied. " +
			"returned gives the report back with a reason, and its launch can hand in a correction while it is current. " +
			"A repeat answers the same receipt and changes no reason. This does not change the steps of the issue.",
		Resource: "settle", Kind: routing.KindSingleton, Key: "{run}/{receipt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.Settlement{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.Receipt{}},
		By:    core.CaseChoice{Value: "state"},
		Cases: core.Cases{"applied": {Entry: applyReportRow(s)}, "returned": {Entry: returnReportRow(s)}},
	}
})
