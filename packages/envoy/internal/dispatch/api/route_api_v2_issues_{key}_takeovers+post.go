package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const issueTakeoverPattern = "/issues/{key}/takeovers"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: issueTakeoverPattern, Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Transfer management of an existing workflow to a Legion tree in the same project. Only the project's proven Legion daemon can call this route. " +
			"Omit parent, send null, or name the current parent to keep the link; the session must then hold architect on the receiving root. " +
			"For a new parent the session must hold architect on the new parent's authority chain, and the issue retains its resolved repository if it had one. " +
			"Send expected_revision as the issue's current management revision (zero before its first takeover); a stale revision returns 409 ISSUE_CHANGED. " +
			"Send acknowledged as the sessions of the architect holders on the issue, its open descendants in this project and its old authority chain. " +
			"A missing acknowledgement or a Dispatch claim on the issue or an open descendant in this project returns 409 TAKE_IN_HELD. Running workers keep their roles. " +
			"Any open descendant without include_children returns 409 TAKE_IN_CHILDREN; the transfer includes only open descendants in the same project. " +
			"A closed issue or receiving tree returns 409 ISSUE_CLOSED. Ordinary parent and priority rules still apply. " +
			"Send operation as a UUID and Idempotency-Key. block_id names the taking task's plan block, or is empty. " +
			"The answer's taken_over receipt gives the new management revision and the sorted keys whose management moved, including the named issue. " +
			"The same receipt appears as taken_in on the issue.updated event. If the operation is already recorded, Dispatch returns its receipt without writing again.",
		Handler:  s.takeOverIssue,
		Resource: "takeovers", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: issueTakeoverInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: issueTakeoverAnswer{}, Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
		}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay: replayKeptOrRecovered(s, s.replayIssueTakeover),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, parentStatusConflictRefusal, parentLoopRefusal, dependencyLoopRefusal,
			{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
			{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
			{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.MoveInheritsP0WithoutScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.TakeoverRevisionChanged, Code: apicode.IssueChanged},
			{Condition: apicode.TakeInForbidden, Code: apicode.TakeInNotPermitted},
			{Condition: apicode.TakeInHasHolder, Code: apicode.TakeInHeld},
			{Condition: apicode.TakeInHasChildren, Code: apicode.TakeInChildren},
		},
	}
})
