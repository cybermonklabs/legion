package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const issueTakeInPattern = "/issues/{key}/take-ins"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: issueTakeInPattern, Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Take an issue into a Legion tree in its project. Only the project's proven Legion daemon can call this route. " +
			"Name the new parent and the current architect's session on that parent's chain. A parent outside the project or a Legion tree, " +
			"or a session without the current role, returns 403 TAKE_IN_NOT_PERMITTED. " +
			"Send tree as the root the daemon reserved. If the parent is under another Legion root, Dispatch refuses with 403 TAKE_IN_NOT_PERMITTED and names both roots. " +
			"Send expected_parent as the parent you read, or null if there was none. A different parent returns 409 ISSUE_CHANGED. " +
			"If the issue is already under the requested parent and tree, the answer is changed: false and Dispatch writes nothing. " +
			"The no-op still returns the receipt if the architect changed. " +
			"A Dispatch claim or role holder on the issue or an open descendant returns 409 TAKE_IN_HELD. " +
			"An architect holder on the old parent chain also returns 409 TAKE_IN_HELD. " +
			"Open descendants without include_children return 409 TAKE_IN_CHILDREN. " +
			"A closed issue or receiving tree returns 409 ISSUE_CLOSED. " +
			"Send operation as a UUID and Idempotency-Key. block_id names the taking task's plan block, or is empty. " +
			"A successful move includes the taken_in receipt in its issue.updated event. The 200 answer gives the issue, the receipt and whether it changed. " +
			"A replay returns the stored result. Moving the issue does not discharge its checks. The issue's ordinary parent, priority and closed-issue rules still apply.",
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
