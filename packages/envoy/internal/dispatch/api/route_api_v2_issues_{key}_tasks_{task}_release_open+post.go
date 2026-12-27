package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/open", Caller: callerRule{Kind: callerTaskRelease}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "As a signed-in person or the issue's own proven daemon, open a closed task for a new take after observing the end of every launch named by its release. " +
			"Send the same release ID with the exact task launch identities.",
		Handler: s.openTask, Resource: "open", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.TaskOpenInput{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal},
	}
})
