package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/runs"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/report", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, Read: core.ReadNoHistory,
		Description: "Read the run's newest accepted, returned or applied receipt if one exists, or its newest historical receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. A run with no report answers 404 RUN_REPORT_NOT_FOUND to a caller who sees the project or is its daemon. A person gets 403. Another session gets 403, and 404 ISSUE_NOT_FOUND for an issue that it does not see. " +
			"For an issue that the caller sees, a token that does not cover its project gets 403, whether or not the run has a report. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body as a handoff read does.",
		Handler: (&Server{Server: s}).getRunReport, Resource: "report", Kind: routing.KindSingleton, Key: "{run}",
		Shape:     core.RouteShape{Status: http.StatusOK, Response: runs.ReceiptWithTrees{}},
		NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal,
			core.ProjectNotCoveredRefusal},
	}
})
