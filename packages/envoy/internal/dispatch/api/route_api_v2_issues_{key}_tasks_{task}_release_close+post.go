package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/close", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Close held custody as its executing daemon or as a person. For an untaken selected task, omit the team run and attempt and use the source daemon or a person's credential. A daemon can supply the release ID it will use to retry the close.",
		Handler:     s.closeTask, Resource: "close", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: taskCloseInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: workflowstore.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
