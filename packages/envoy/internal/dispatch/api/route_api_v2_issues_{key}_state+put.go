package api

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/state", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Set an issue's state, recording an optional reason in the same write as the state " +
			"and any option moves, a bearer naming its session in actor. state: backlog puts it on the " +
			"backlog; state: done closes it, withdrawing open asks and releasing its claim; every state " +
			"the Legion lifecycle holds is taken. reason is posted as an ordinary issue message in the " +
			"same transaction; omitted or null posts none. " +
			routeDescriptionNumbers.Sprintf("A reason longer than the %d-unit event body limit, measured in UTF-16 units, is 400 CAP_EXCEEDED. ",
				contracts.DispatchEventBodyMax) +
			"include_children moves open issues below with " +
			"it; unlink_children makes open direct children roots; expected_sequence fences the write on " +
			"the issue's sequence; dry_run plans without writing. A body equal to the present state from " +
			"the caller who set it with no relatives moving answers 200 and writes nothing. " +
			childStatusRightsText +
			"Answers the issue and changed. 400 STATE_INVALID for an unrecognized state, 409 PARENT_STATUS_CONFLICT " +
			"when a close would leave open issues below, 409 ISSUE_CHANGED when expected_sequence is " +
			"stale, 404 ISSUE_NOT_FOUND.",
		Handler:  s.putIssueStateV2,
		Resource: "state", Kind: kindState,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"triage": issues.StateInput{}, "icebox": issues.StateInput{}, "backlog": issues.StateInput{},
			"todo": issues.StateInput{}, "in_progress": issues.StateInput{}, "testing": issues.StateInput{},
			"needs_review": issues.StateInput{}, "retro": issues.StateInput{}, "done": issues.StateInput{},
		}},
		Shape: routeShape{
			Status: http.StatusOK, Response: statusChangeAnswer{},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: parentStatusConflictBody{}}},
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay: replayRecovered(s, s.replayIssueState),
		Refusals: documentRefusals(
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, parentLoopRefusal,
			issueStatusInvalidRefusal, parentStatusConflictRefusal,
			messageInvalidRefusal, messageInputRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal,
			apicode.Refusal{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			apicode.Refusal{Condition: apicode.StatusWriterNotPermitted, Code: apicode.StatusWriteNotPermitted},
			apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
			apicode.Refusal{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			apicode.Refusal{Condition: apicode.IssueChecksUnpassed, Code: apicode.IssueChecksNotPassing},
			apicode.Refusal{Condition: apicode.IssueChecksUnread, Code: apicode.IssueChecksUnreadable},
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged},
		),
	}
})
