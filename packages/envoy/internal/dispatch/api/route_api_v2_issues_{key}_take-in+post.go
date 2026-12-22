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
			"For take_in or takeover, send tree as the reserved Legion root; a mismatched root, a parent outside the project or a Legion tree, " +
			"or a session without the required role returns 403 TAKE_IN_NOT_PERMITTED. " +
			"For a parent move, send expected_parent as the parent you read, or null if there was none. A changed parent or management revision returns 409 ISSUE_CHANGED. " +
			"A Dispatch claim on the issue or an included open descendant returns 409 TAKE_IN_HELD. A takeover transfers only descendants in the same project. " +
			"Any open descendant without include_children returns 409 TAKE_IN_CHILDREN. " +
			"A closed issue or receiving tree returns 409 ISSUE_CLOSED. The ordinary parent, priority and closed-issue rules still apply. " +
			"Send operation as a UUID and Idempotency-Key. block_id names the taking task's plan block, or is empty. " +
			"A successful write includes the taken_in receipt in its issue.updated event, including when takeover keeps the parent. " +
			"The 200 answer gives the issue, receipt and whether the request wrote a change. The receipt's revision is zero for a take-in and the new management revision for a takeover. " +
			"A takeover receipt includes issues, the keys whose management changed, sorted by key and including the issue named by the request. " +
			"For kind sub_workflow, name the declaring issue in both the path and parent, its tree, session, generation (zero before its first run) and operation UUID. " +
			"Name each child's key, task, block_id and manager_role in children. All children move management together, without moving their parent links. " +
			"The receipt names the operation, kind and each child's management_revision. A repeat under the same HTTP key replays the first answer. Repeating the same operation and terms under a new key returns changed: false. " +
			"Other terms under the same operation return 409 OPERATION_REUSED. Another live sub-workflow operation holding a child returns 409 TAKE_IN_HELD. " +
			"Moving work does not discharge its checks.",
		Handler:  s.takeInIssue,
		Resource: "take-in", Kind: kindCollection,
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
			{Condition: apicode.TakeInOtherOperationTerms, Code: apicode.TakeInOperationReused},
		},
	}
})
