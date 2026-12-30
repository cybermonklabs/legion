package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}/acknowledgement", Caller: core.CallerRule{Kind: core.CallerWorkflowWaitSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightPathForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs},
		Description: "The current proven architect acknowledges the first matching answer or deadline. " +
			"For an answer, send answer_event_id. For a deadline, send the declaration event ID in deadline_event_id. " +
			"Repeating the same disposition returns the existing receipt. A daemon can settle the wait for its exact task launch.",
		Handler: (&server{Server: s}).putWorkflowWaitAcknowledgement, Resource: "acknowledgement", Kind: core.KindSingletonForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: workflowWaitAcknowledgement{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		NoCommand: "program-only:workflow-wait",
		IDs:       &core.IdRoute{Reason: "the full UUID of the exact wait this acknowledgement settles"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.AskInvalidRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportConflictRefusal,
			{Condition: apicode.WorkflowWaitAbsent, Code: apicode.WorkflowWaitMissing},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
