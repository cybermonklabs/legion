package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var routePatchAsksId = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/asks/{id}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Change an open ask: reword it, " +
			"its author or a credential holding the person scope (another session's ask is 403 NOT_AUTHOR otherwise), a " +
			"block ask's `:::ask` block rewritten with it; or hand it to another person asked_of, the email of somebody " +
			"who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), which needs the person scope: the ask waits on them " +
			"from now on, wherever its issue goes, and naming the assignee of its own issue empties the field instead, so the " +
			"ask follows its issue again; either way the row records who handed it on and when (asked_of_by, asked_of_at). " +
			limitedAssigneeDescription +
			"A body naming both, or neither, is 400 INVALID_ASK. A bearer names its session in actor on a reword; a hand-on " +
			"is the person's act, recorded as the person the credential acts for, and a token the secrets broker minted " +
			"for a person's pod, which acts for its person but is not the person, is refused it, 403 PERSON_POD_TOKEN. " +
			"Answers the ask as GET /api/v2/asks/{id} reads it. An ask that is not open is 409 ASK_NOT_OPEN, an approval " +
			"request's wording 409 ASK_KIND_FIXED, an ask on a closed issue 409 ISSUE_CLOSED. 404 ASK_NOT_FOUND for an " +
			"id no ask has and, before every rule over what the stored ask holds, for an ask the caller may not read: " +
			"one of a project it does not read, or of an agent's conversation that the conversation's rule does not " +
			"let it read.",
		Handler:  s.editAskV2,
		Resource: "asks", Kind: kindItem, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: editAskV2Input{}},
		Shape:       routeShape{Status: http.StatusOK, Response: askWriteV2{}},
		Authorities: []authorityRule{askAskedOfAuthority},
		Scope:       scopeProject, ProjectOf: projectPathAsk,
		WritesContent: true,
		IDs:           v2AskIDs(),
		HidesRow:      func(id string) error { return askNotFoundV2(id) },
		Refusals: documentRefusals(
			undeclaredKeyRefusal, askMissingRefusal, notAuthorRefusal, assigneeNotSignedInRefusal, valuePastBoundRefusal,
			issueClosedRefusal, documentDeletedRefusal, askBlockMissingRefusal, documentPastSizeBoundRefusal, askInvalidRefusal,
			earlierPageRefusedRefusal, deletedSinceReadRefusal,
			apicode.Refusal{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			apicode.Refusal{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			apicode.Refusal{Condition: apicode.AskBlockUnrepresentable, Code: apicode.AskBlockText},
			apicode.Refusal{Condition: apicode.PersonPodDecision, Code: apicode.PersonPodToken},
		),
		DecisionBlockExempt: askEditExemption,
	}
})
