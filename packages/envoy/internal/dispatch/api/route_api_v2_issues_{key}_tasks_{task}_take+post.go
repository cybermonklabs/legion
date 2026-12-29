package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow, store.OwnerReadsTeamPlan},
		Method:     http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/take", Caller: callerRule{Kind: callerReportDaemon}, Versions: onlyV2,
		Sight: sightPath, Scope: scopeProject, ProjectOf: projectPathIssue,
		Description: "Take a task at its saved readiness revision. Use @plan for the issue's plan task. The proven executing daemon supplies the durable request ID. For another issue's work it names its active team issue and confirms capability for the source repository and role. An exact retry returns the current grant.",
		Handler:     s.takeTask, Resource: "take", Kind: kindSingleton, Key: "{task}",
		Body:         requestBody{Kind: bodyJSON, Type: report.TaskTake{}},
		Shape:        routeShape{Status: http.StatusOK, Response: report.TaskGrant{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, runReportInputRefusal, runReportForbiddenRefusal,
			runReportMissingRefusal, runReportConflictRefusal, taskNeedsFleetBehindRefusal},
	}
})
