package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/asks", Auth: authAny, Versions: onlyV2,
		Description: "Open a question ask on an issue, a bearer " +
			"naming its session in actor: kind question (the default) and no other, at most 8 options with unique " +
			"labels, urgency low, med (the default), high or blocking. asked_of names a signed-in person's " +
			"email; otherwise the issue assignee or project default receives the ask. " +
			"A caller without person scope may name asked_of. An unknown email is 400 ASSIGNEE_NOT_ALLOWED and creates nothing. " +
			"An explicit recipient remains selected after reassignment, even if they were the issue's assignee when the ask opened. " +
			"The answer names that recipient in waiting_on_person, and ask.opened records asked_of. " +
			"anchor={artifact, quote, occurrence?} creates a quote mark. anchor={artifact, mark_id} uses an existing browser mark. " +
			"The server stores the ask ID and author on a quote mark in the live document, not rendered Markdown. " +
			"A quote mark growing combined comment, suggestion and ask mark IDs and authors beyond " + docs.MaxAnchorSizeText() +
			" is 413 REQUEST_TOO_LARGE with the bound and both sizes. " +
			"A retired anchor document is 409 DOCUMENT_RETIRED. A retired issue decisions document is instead 409 DECISIONS_ARE_NODES. Neither stores anything. " +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write commits, a " +
			"related-item check searches the project for the question and waits at most 5 seconds; the advice's " +
			"suggestions say whether it found related items (outcome, with the reason in missing when not made), how it " +
			"searched, and the three items most like it with each ask item's answer state, and, where the meaning " +
			"search answered, other_projects: at most 2 answered question asks of other projects. 400 INVALID_ASK for " +
			"a question it refuses, 400 ASK_KIND_INPUT for any other kind, 400 CAP_EXCEEDED past a bound, 409 ISSUE_CLOSED on a closed issue, 404 " +
			"ISSUE_NOT_FOUND.",
		Handler:  s.createIssueAskV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: createAskInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: askWriteV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{suggestionsOnlyAdvice{}}, Refusals: anchorRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: askOpenRefusals(issueMissingRefusal, issueClosedRefusal, anchorDocumentMissingRefusal),
	}
})
