package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/asks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Open a question ask on an issue, a bearer " +
			"naming its session in actor: kind question (the default) and no other, at most 8 options with unique " +
			"labels, urgency low, med (the default), high or blocking. asked_of names a signed-in person's " +
			"email; otherwise the issue assignee or project default receives the ask. " +
			"under names the node of the issue's conversation tree the ask is written under: the issue itself, dispatch://KEY, or the dispatch:// address of an ask, a comment, a message, a requirement or a check of the issue, a rejected requirement or check included; the ask then stands under it by one part_of, and the answer and the ask.opened event repeat its canonical address in under. after, sent with under, names the node right above the ask's place among the nodes that stand right under under, or under itself for the first place; the ask keeps that place whatever is written later, and without after it stands after every node under under made before it. An after that names no such node the caller can read is 400 UNDER_INPUT. A person's ask written under a node and asked of nobody waits on agents: its waiting_on is agent until a reply decides the turn, so no person's Inbox count or waiting count holds it, and its ask.opened reaches the issue's claimant, or the sessions its spec credits where no session claims the issue. An agent answers it with a comment under it and closes it with POST /api/v1/asks/{id}/resolve. " +
			limitedAssigneeDescription + limitedLinkMentionDescription +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write commits, a " +
			"related-item check searches the project for the question and waits at most 5 seconds; the advice's " +
			"suggestions say whether it found related items (outcome, with the reason in missing when not made), how it " +
			"searched, and the three items most like it with each ask item's answer state, and, where the meaning " +
			"search answered, other_projects: at most 2 answered question asks of other projects. 400 INVALID_ASK for " +
			"a question it refuses or an under beside an anchor, 400 UNDER_INPUT for an under that names no node of the issue the caller can read, " +
			"in the same words whatever the cause, 400 ASK_KIND_INPUT for any other kind, 400 CAP_EXCEEDED past a bound, 409 ISSUE_CLOSED on a closed issue, 404 " +
			"ISSUE_NOT_FOUND.",
		Handler:  s.createIssueAskV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: createAskInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: askCreatedV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{suggestionsOnlyAdvice{}}, Refusals: anchorRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: askOpenRefusals(issueMissingRefusal, issueClosedRefusal, anchorDocumentMissingRefusal, underRefusal, afterRefusal),

		DecisionBlockExempt: askExemption,
	}
})
