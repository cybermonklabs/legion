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
		Method:     http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report-returns/{receipt}", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Return an accepted receipt as the issue's own proven daemon. Send a nonblank reason. The receipt stays readable, " +
			"and its launch can submit a correction only if still current. Repeating the same return is safe; it does not change the reason.",
		Handler: s.putRunReportReturn, Resource: "report-returns", Kind: kindItem, Key: "{run}/{receipt}",
		Body: requestBody{Kind: bodyJSON, Type: runReportReturnInput{}}, Shape: routeShape{Status: http.StatusOK, Response: report.Receipt{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})
