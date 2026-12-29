package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodGet, Pattern: "/issues/{key}/runs/{run}/report", Caller: callerRule{Kind: callerReportSession}, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory,
		Description: "Read the run's newest accepted, returned or applied receipt if one exists, or its newest historical receipt. " +
			"Only the issue's own proven daemon or the receipt's proven worker can read it. A run with no report answers 404.",
		Handler: s.getRunReport, Resource: "report", Kind: kindSingleton, Key: "{run}",
		Shape:     routeShape{Status: http.StatusOK, Response: report.Receipt{}},
		NoCommand: "program-only:run-report",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal},
	}
})
