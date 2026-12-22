package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const issueTakeInPattern = "/issues/{key}/take-in"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: issueTakeInPattern, Auth: authAny, Versions: onlyV2,
		Description: "Take work into a Legion tree in its project. Only the project's proven Legion daemon can call this route. " +
			"For kind take_in (the default), name the new parent and the current architect's session on that parent's chain. " +
			"If the issue already has that parent in the reserved tree, Dispatch returns changed: false and writes nothing, even if the architect changed. " +
			"A role holder on the issue or an open descendant, or an architect holder on the old parent chain, returns 409 TAKE_IN_HELD. " +
			"For kind takeover, a null parent or the current parent keeps the parent link; the session must then hold architect on the receiving root. " +
			"Otherwise the session must hold architect on the new parent's authority chain. " +
			"A takeover that moves the issue keeps its original resolved repository if it had one. " +
			"Send expected_revision as the issue's current management revision (zero before its first takeover). " +
			"Send acknowledged as the sessions of all architect holders on the issue, its open descendants in this project and its old authority chain. " +
			"A missing acknowledgement returns 409 TAKE_IN_HELD; running workers keep their roles. " +
			"For kind subset, leave parent unset or null. Send the source generation (an integer of at least 1) and a nonempty list of distinct IDs in block_ids. " +
			"The source and the receiving root must share a top ancestor within their project. " +
			"The session must hold architect on an issue in the receiving tree, and the receiving tree must not already manage the source. " +
			"A block held in that generation by another operation returns 409 TAKE_IN_HELD and names its tree and operation. Dispatch reserves all requested blocks or none. " +
			"For all kinds, send tree as the reserved Legion root. A mismatched root or a session without the required role returns 403 TAKE_IN_NOT_PERMITTED. " +
			"For take_in and takeover, send expected_parent as the parent you read, or null if there was none. A changed parent or management revision returns 409 ISSUE_CHANGED. " +
			"A Dispatch claim on the issue or an included open descendant returns 409 TAKE_IN_HELD. A takeover transfers only descendants in the same project. " +
			"Any open descendant without include_children returns 409 TAKE_IN_CHILDREN. " +
			"A closed issue or receiving tree returns 409 ISSUE_CLOSED. The ordinary parent, priority and closed-issue rules still apply. " +
			"Send operation as a UUID and Idempotency-Key. For take_in and takeover, block_id names the taking task's plan block, or is empty. " +
			"A take-in or takeover write includes the taken_in receipt in its issue.updated event, including when takeover keeps the parent. " +
			"The 200 answer gives the issue, receipt and whether the request wrote a change. The receipt's revision is zero except for takeover, which returns the new management revision. " +
			"A takeover receipt includes issues, the keys whose management changed, sorted by key and including the issue named by the request. " +
			"A subset receipt gives the source generation and lists the reserved block_ids in sorted order. A subset replay returns the same receipt with changed: false. " +
			"Changing the source, tree, session, generation or set of blocks under a recorded operation returns 409 OPERATION_REUSED. " +
			"Other replays return the stored result. Moving work does not discharge its checks.",
		Handler:  s.takeInIssue,
		Resource: "take-in", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: issueTakeInInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: issueTakeInAnswer{}, Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
		}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay:    s.issueTakeInReplay(),
		RefuseKey: s.refuseIssueTakeInKey,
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
			{Condition: apicode.TakeInOperationChanged, Code: apicode.TakeInOperationReused},
			{Condition: apicode.TakeInHasChildren, Code: apicode.TakeInChildren},
		},
	}
})
