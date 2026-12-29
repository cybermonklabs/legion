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
		Method:     http.MethodPut, Pattern: "/issues/{key}/runs/{run}/report-applications/{receipt}", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Mark an accepted receipt applied after the issue's own proven daemon has applied it. Repeating an application gives the same receipt. " +
			"A cancelled launch or a returned receipt cannot be applied. This route does not change the step projection or advance the workflow.",
		Handler: s.putRunReportApplication, Resource: "report-applications", Kind: kindItem, Key: "{run}/{receipt}",
		Shape: routeShape{Status: http.StatusOK, Response: report.Receipt{}},
		Scope: scopeProject, ProjectOf: projectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-report",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportMissingRefusal, runReportConflictRefusal},
	}
})
