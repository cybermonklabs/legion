package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsTaskInputs, store.OwnerReadsTaskWorkflow},
		Method:     http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}/acknowledgement", Caller: callerRule{Kind: callerWorkflowWaitSession}, Versions: onlyV2,
		Sight: sightPath,
		Description: "The current proven architect acknowledges the first matching answer or deadline. " +
			"For an answer, send answer_event_id. For a deadline, send the declaration event ID in deadline_event_id. " +
			"Repeating the same disposition returns the existing receipt. A daemon can settle the wait for its exact task launch.",
		Handler: s.putWorkflowWaitAcknowledgement, Resource: "acknowledgement", Kind: kindSingleton, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: workflowWaitAcknowledgement{}},
		Shape: routeShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		NoCommand: "program-only:workflow-wait",
		IDs:       &idRoute{Reason: "the full UUID of the exact wait this acknowledgement settles"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, askInvalidRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportConflictRefusal,
			{Condition: apicode.WorkflowWaitAbsent, Code: apicode.WorkflowWaitMissing},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
