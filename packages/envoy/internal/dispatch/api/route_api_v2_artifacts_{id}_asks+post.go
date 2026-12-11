package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Auth: authAny, Versions: onlyV2,
		Description: "Open a question ask on a project document, a " +
			"bearer naming its session in actor: at most 8 options with unique labels, urgency low, med (the default), high " +
			"or blocking. asked_of names a signed-in person's email; otherwise the project default receives the ask. " +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write " +
			"commits, a related-item check searches the document's project for the question and waits at most 5 seconds; " +
			"the advice's suggestions say whether it found related items (outcome, with the reason in missing when not " +
			"made), how it searched, and the three items most like it with each ask item's answer state. 400 INVALID_ASK or " +
			"ASK_KIND_INPUT for a question it refuses, 400 CAP_EXCEEDED past a bound, 400 ARTIFACT_LINKED for an issue's " +
			"document, whether or not retired: use POST /api/v2/issues/{key}/asks for it. A conversation's file is " +
			"400 ARTIFACT_AGENT_OWNED. A missing document is 404 ARTIFACT_NOT_FOUND. An unknown asked_of email is " +
			"400 ASSIGNEE_NOT_ALLOWED and creates nothing. A caller without the person scope may also name asked_of. " +
			"That explicit recipient stays selected, and the response names them in waiting_on_person while " +
			"ask.opened records asked_of. An anchor is {artifact, quote, occurrence?} for a new quote mark or " +
			"{artifact, mark_id} for an existing browser mark. Dispatch writes the ask ID and author on a quote " +
			"mark. These marks belong to the live document, not its rendered Markdown. A quote mark that increases " +
			"the total size of comment, suggestion and ask mark IDs and authors past " + docs.MaxAnchorSizeText() +
			" returns 413 CAP_EXCEEDED with the limit and both sizes. An anchor in a retired document returns " +
			"409 DOCUMENT_RETIRED and writes nothing.",
		Handler:  s.createArtifactAskV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: createAskInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: askWriteV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{suggestionsOnlyAdvice{}}, Refusals: anchorRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		Refusals: askOpenRefusals(projectDocumentRefusals()...),
	}
})
