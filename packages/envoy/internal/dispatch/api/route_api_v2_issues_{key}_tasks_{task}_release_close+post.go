package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow, store.OwnerReadsPlanGraph},
		Method:     http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/close", Caller: callerRule{Kind: callerTaskRelease}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Close held custody of the entire task as a signed-in person or as its executing team's proven daemon. " +
			"A daemon can supply the release ID it will use to retry that close. " +
			"For an untaken selected task, omit the team run, attempt and release ID and use the issue's own proven daemon or a signed-in person's credential. " +
			"The reply identifies the release and the launches whose end must be observed before opening it.",
		Handler: s.closeTask, Resource: "close", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.TaskCloseInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
