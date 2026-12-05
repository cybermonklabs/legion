package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerDeliverySession, store.OwnerIssueAncestors, store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments, store.OwnerLookupOpenApprovalAsks, store.OwnerNamedSessionNode, store.OwnerReferenceRows, store.OwnerSessionProject},
		Description: "Comment on a project document or one of its quotes" +
			", a bearer naming its session in actor: a reply names the " +
			"comment it answers in reply_to, and a suggestion replace_with proposes text for its anchored quote. Answers " +
			"201 the comment with ask_waiting_on beside it (a project document's comment carries no advice); a repeat " +
			"under its Idempotency-Key answers the comment as it stands, its owed mentions sent again. 400 " +
			"INVALID_COMMENT for an empty body on a comment that carries no suggestion, 400 CAP_EXCEEDED " +
			"past a bound, 400 ARTIFACT_LINKED for an issue's document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, " +
			"404 ARTIFACT_NOT_FOUND. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " " +
			sessionSightDescription("A mention of a session, or of a role whose holder is a session,", "the document's"),
		Handler:  s.createArtifactCommentV2,
		Resource: "comments", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: commentInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: commentWriteResponse{}, Advice: writeAdvice{}, Refusals: anchorRefusalAnswers()},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		Replay:   replayRecovered(s, s.replayComment),
		Refusals: commentWriteRefusals(projectDocumentRefusals(sessionOutsideProjectRefusal, envoyUnreachableRefusal)...),
	}
})
