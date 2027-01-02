package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/reports/{receipt}", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon, core.Worker}},
		Sight:    routing.SightPath, FullMembersOnly: true, Read: core.ReadNoHistory,
		Description: "Read one report of a run in its current state, by its receipt. " +
			"The receipt latest is the run's newest accepted, returned or applied report if it has one, or its newest historical report. " +
			"Only the issue's own proven daemon or the report's proven worker can read it. " +
			"A run with no report answers latest with 404 RUN_HAS_NO_REPORT, and a receipt that the run does not hold is 404 RUN_REPORT_NOT_FOUND: " +
			"both to a caller who sees the project or is its daemon. A person gets 403. Another session gets 403, and 404 ISSUE_NOT_FOUND for an issue that it does not see. " +
			"For an issue that the caller sees, a token that does not cover its project gets 403, whether or not the run has a report. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body.",
		Handler: (&Server{Server: s}).getNamedOrLatestRunReport, Resource: "reports", Kind: routing.KindItem, Key: "{run}/{receipt}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.RunReportRead{}}, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal,
			{Condition: apicode.RunWithoutReport, Code: apicode.RunHasNoReport},
			core.ProjectNotCoveredRefusal},
	}
})

const latestReceipt = "latest"

var errRunHasNoReport = core.Errorf(apicode.RunHasNoReport, "the run has no report")

func (s *Server) getNamedOrLatestRunReport(w http.ResponseWriter, r *http.Request) {
	receipt, missing := r.PathValue("receipt"), legionkit.ErrReportMissing
	if receipt == latestReceipt {
		receipt, missing = "", errRunHasNoReport
	}
	s.readRunReport(w, r, receipt, missing, core.RunReportRecovery{})
}
