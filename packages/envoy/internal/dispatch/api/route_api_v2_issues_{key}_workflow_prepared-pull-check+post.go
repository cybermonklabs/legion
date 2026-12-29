package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodPost, Pattern: "/issues/{key}/workflow/prepared-pull-check", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeNoWrite, ProjectOf: projectPathIssue, NoRequestKey: true,
		Description: "Check whether the unique current same-repository open pull on the legacy task's branch contains every supplied saved input. " +
			"Only the issue's own proved daemon may call this read. The daemon supplies the complete saved input map and checks the saved attempt before using the answer. " +
			"If supplied, number and head must match the observed pull. Only reason prepared includes the pull and permits a prepared start.",
		Handler: s.checkPreparedPull, Resource: "prepared-pull-check", Kind: kindComputation,
		Body:      requestBody{Kind: bodyJSON, Type: preparedPullCheckInput{}},
		Shape:     routeShape{Status: http.StatusOK, Response: preparedPullCheckResult{}},
		NoCommand: "program-only:task-workflow",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal},
	}
})
