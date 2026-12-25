package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/workflow/waits/{id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Declare a wait on the named revision of an ask of this issue. The issue's current architect, " +
			"using its proven session, names the exact ask, revision and optional deadline. An identical wait ID " +
			"returns the existing declaration. A person who already answered the named revision resolves the wait immediately. " +
			"A different ask, revision or deadline cannot replace the declaration. A daemon can declare a wait for an exact current task launch.",
		Handler: s.putWorkflowWait, Resource: "waits", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: workflowWaitRequest{}},
		Shape: routeShape{Status: http.StatusOK, Response: workflowstore.WorkflowWait{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		NoCommand: "program-only:workflow-wait",
		IDs:       &idRoute{Reason: "an exact issue wait UUID supplied by its architect"},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, askMissingRefusal, issueClosedRefusal, askInvalidRefusal,
			runReportInputRefusal, runReportForbiddenRefusal, runReportConflictRefusal,
			{Condition: apicode.QuestionEditedSinceRead, Code: apicode.AskEdited},
			{Condition: apicode.WorkflowWaitNotOnPerson, Code: apicode.AskNotOpen},
			{Condition: apicode.WorkflowWaitCallerWrong, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.WorkflowWaitChanged, Code: apicode.IssueChanged},
		},
	}
})
