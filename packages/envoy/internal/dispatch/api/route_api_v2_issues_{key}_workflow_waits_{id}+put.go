package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Caller: callerRule{Kind: callerWorkflowWaitSession}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Declare a wait on the named revision of an ask of this issue. The issue's current architect, " +
			"using its proven session, names the exact ask and revision. An identical wait ID returns the existing declaration. " +
			"A person's action on that revision can already answer the wait. A different ask or revision cannot replace the declaration.",
		Handler: s.putWorkflowWait, Resource: "waits", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: workflowstore.WorkflowWaitDeclaration{}},
		Shape: routeShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		NoCommand: "program-only:workflow-wait",
		IDs:       &idRoute{Reason: "an exact issue wait UUID supplied by its architect"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, askMissingRefusal, issueClosedRefusal, askInvalidRefusal,
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.WorkflowWaitNotOnPerson, Code: apicode.AskNotOpen},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
