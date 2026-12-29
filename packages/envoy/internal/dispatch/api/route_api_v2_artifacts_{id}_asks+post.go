package api

import (
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var routePostArtifactsIdAsks = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Open a question ask on a project document, a " +
			"bearer naming its session in actor: at most 8 options with unique labels, urgency low, med (the default), high " +
			"or blocking. asked_of names a signed-in person's email; otherwise the project default receives the ask. " +
			limitedAssigneeDescription + limitedLinkMentionDescription +
			"Answers 201 the ask as GET /api/v2/asks/{id} reads it, with advice beside it. After the write " +
			"commits, a related-item check searches the document's project for the question and waits at most 5 seconds; " +
			"the advice's suggestions say whether it found related items (outcome, with the reason in missing when not " +
			"made), how it searched, and the three items most like it with each ask item's answer state. 400 INVALID_ASK or " +
			"ASK_KIND_INPUT for a question it refuses, 400 CAP_EXCEEDED past a bound, 400 ARTIFACT_LINKED for an issue's " +
			"document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.openDocumentAskV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: askroutes.CreateAskInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: displaymodel.AskWriteV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{displaymodel.SuggestionsOnlyAdvice{}}, Refusals: anchorRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		Refusals: askOpenRefusals(projectDocumentRefusals()...),

		DecisionBlockExempt: askExemption,
	}
})
