package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const issueTakeInPattern = "/issues/{key}/take-ins"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: issueTakeInPattern, Auth: authAny, Versions: onlyV2,
		Description: "Take work into a Legion tree in its project. Only the project's proven Legion daemon can call this route. " +
			"Name the new parent and the current architect's session on that parent's authority chain. " +
			"If the issue already has that parent in the reserved tree, Dispatch returns changed: false and writes nothing, even if the architect changed. " +
			"A role holder on the issue or an open descendant, or an architect holder on the old authority chain, returns 409 TAKE_IN_HELD. " +
			"Send tree as the reserved Legion root; a mismatched root, a parent outside the project or a Legion tree, " +
			"or a session without the required role returns 403 TAKE_IN_NOT_PERMITTED. " +
			"Send expected_parent as the parent you read, or null if there was none. A changed parent returns 409 ISSUE_CHANGED. " +
			"A Dispatch claim on the issue or an open descendant returns 409 TAKE_IN_HELD. " +
			"Any open descendant without include_children returns 409 TAKE_IN_CHILDREN. " +
			"A closed issue or receiving tree returns 409 ISSUE_CLOSED. Ordinary parent and priority rules still apply. " +
			"Send operation as a UUID and Idempotency-Key. block_id names the taking task's plan block, or is empty. " +
			"A successful move includes the taken_in receipt in its issue.updated event. Moving work does not discharge its checks.",
		Handler:  s.takeInIssue,
		Resource: "take-ins", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: issueTakeInInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: issueTakeInAnswer{}, Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
		}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay: replayKeptOrRecovered(s, s.replayIssueTakeIn),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, parentStatusConflictRefusal, parentLoopRefusal, dependencyLoopRefusal,
			{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
			{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
			{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.MoveInheritsP0WithoutScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.TakeInParentMoved, Code: apicode.IssueChanged},
			{Condition: apicode.TakeInForbidden, Code: apicode.TakeInNotPermitted},
			{Condition: apicode.TakeInHasHolder, Code: apicode.TakeInHeld},
			{Condition: apicode.TakeInHasChildren, Code: apicode.TakeInChildren},
		},
	}
})
