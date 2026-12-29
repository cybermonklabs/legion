package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/runs/{run}/reports/{receipt}", Caller: callerRule{Kind: callerReportSession}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read the named receipt in its current state, including when a later report replaced a returned receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body as a handoff read does.",
		Handler: s.getRunReport, Resource: "reports", Kind: kindItem, Key: "{run}/{receipt}",
		Shape: routeShape{Status: http.StatusOK, Response: runReportRead{}}, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal},
	}
})
