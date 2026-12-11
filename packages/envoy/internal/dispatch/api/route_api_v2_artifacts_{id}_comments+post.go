package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Auth: authAny, Versions: onlyV2,
		Description: "Comment on a project document or one of its quotes" +
			", a bearer naming its session in actor: a reply names the " +
			"comment it answers in reply_to, and a suggestion replace_with proposes text for its anchored quote. Answers " +
			"201 the comment with ask_waiting_on beside it (a project document's comment carries no advice); a repeat " +
			"under its Idempotency-Key answers the comment as it stands, its owed mentions sent again. 400 " +
			"INVALID_COMMENT for an empty body on a comment that carries no suggestion, 400 CAP_EXCEEDED " +
			"past a bound, 400 ARTIFACT_LINKED for an issue's document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, " +
			"404 ARTIFACT_NOT_FOUND. An issue's document is ARTIFACT_LINKED whether or not retired. Use " +
			"POST /api/v2/issues/{key}/comments for it. This route creates comments and suggestions, not comments " +
			"on issue or agent-conversation artifacts. visibility is project by default, for every reader of " +
			"the document. author is refused 400 VISIBILITY_NOT_ADMITTED, naming comment, or 403 AUTHOR_NAMES_NOBODY " +
			"when the credential proves no author, as with the shared bearer. Any other visibility is " +
			"400 INVALID_ATTRIBUTE_VALUE. Each refusal stores nothing. " +
			"An anchor is {artifact, quote, occurrence?} for a new quote mark or {artifact, mark_id} for an existing " +
			"browser mark. Dispatch writes the comment ID and author on a quote mark in the live document, " +
			"not its rendered Markdown. A reply inherits its root's anchor and cannot supply another. " +
			"reply_to_block names a block of reply_to, including in an ask thread. With ask_id instead, it names " +
			"one part of that ask. A missing target or a block or part the target no longer " +
			"holds returns 400 INVALID_COMMENT. Dispatch checks the target under the owner lock before finding " +
			"its block. A reply to a deleted comment is 409 POST_DELETED. Existing replies keep their body and " +
			"place. A new quote comment on a retired document is 409 DOCUMENT_RETIRED and writes nothing. A reply " +
			"to an existing thread on its quote is accepted and writes nothing into the document. " +
			replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A block quote ambiguity carries no candidate ranges. " +
			commentPartiesDescription + " " +
			fmt.Sprintf("A document margin holds at most %s per record and %s overall. A record contains the comment "+
				"and its replies, or the suggestion and its replacement. A write that exceeds either bound and "+
				"increases its size returns 413 CAP_EXCEEDED with the bound and both sizes. A quote mark that "+
				"increases mark IDs and authors past the document's %s mark limit returns 413 CAP_EXCEEDED.",
				docs.MaxMarginRecordSizeText(), docs.MaxMarginSizeText(), docs.MaxAnchorSizeText()),
		Handler:  s.createArtifactCommentV2,
		Resource: "comments", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: commentInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: commentWriteResponse{}, Advice: writeAdvice{}, Refusals: anchorRefusalAnswers()},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		Replay:   replayRecovered(s, s.replayComment),
		Refusals: commentWriteRefusals(projectDocumentRefusals()...),
	}
})
