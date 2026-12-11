package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/comments", Auth: authAny, Versions: onlyV2,
		Description: "Comment on an issue, a quote of one of its documents, or an ask, a bearer naming its session in actor: a " +
			"reply names the comment it answers in reply_to and one block of it in reply_to_block; with ask_id in place of " +
			"reply_to, reply_to_block names one part of that ask. mentions target (role:<name> or session:<id>; at " +
			"most 10 parties that get the comment delivered, those the body names outside code included) deliver the " +
			"comment in delivery's mode (btw, aside or steer, the default), and a suggestion " +
			"replace_with proposes text for its anchored quote. visibility is project, the default; author is refused " +
			"400 VISIBILITY_NOT_ADMITTED, naming the kind comment, and nothing is stored, because not every read of a " +
			"comment binds the visibility predicate. A credential proving no author, such as the shared bearer, is 403 AUTHOR_NAMES_NOBODY for author visibility. " +
			"Any other visibility is 400 INVALID_ATTRIBUTE_VALUE. Each visibility refusal stores nothing. " +
			"Project visibility makes the comment readable to every reader of its issue or document. " +
			"A reply to a resolved thread reopens it, unless the root " +
			"is a decided suggestion. A closed issue takes a comment but refuses a suggestion, 409 ISSUE_CLOSED; a " +
			"reply to a deleted comment is 409 POST_DELETED, a withdrawn post taking no new text. Answers " +
			"201 the comment with ask_waiting_on and advice beside it; a repeat under its Idempotency-Key answers the " +
			"comment as it stands, its owed mentions sent again. 400 INVALID_COMMENT, MENTION_INPUT or TURN_REQUIRES_ASK " +
			"for a comment it refuses, 400 CAP_EXCEEDED past a bound, 409 ROUTE_CHANGED when the issue's route moves under " +
			"the write, 404 ISSUE_NOT_FOUND. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " " +
			commentPartiesDescription + " " +
			"A comment anchor uses anchor={artifact, quote, occurrence?} for a new quote mark or anchor={artifact, mark_id} for an existing browser mark. " +
			"A reply inherits its root's anchor and cannot supply another. reply_to_block names a block of reply_to even in an ask thread. " +
			"Without reply_to, it requires ask_id and names an ask part. A missing target or removed block or part is 400 INVALID_COMMENT. " +
			"The handler checks the target under the owner lock before resolving its block. A block quote ambiguity includes no candidate ranges. " +
			"On POST /api/v2/comments/{id}/replies, reply_to_block names a block of comment {id}, never an ask part. " +
			"The same quote fields apply there and on POST /api/v2/artifacts/{id}/comments. " +
			"A comment on a retired document quote is 409 DOCUMENT_RETIRED, or 409 DECISIONS_ARE_NODES for a retired issue decisions document. " +
			"A reply to an existing thread on such a quote is accepted and writes nothing into the document. " +
			"A reply written before its parent's deletion keeps its own body and thread position. " +
			"A margin record contains a comment and its replies, or a suggestion and its replacement. It holds at most " +
			docs.MaxMarginRecordSizeText() + ", and the document margin at most " + docs.MaxMarginSizeText() + ". " +
			"A write growing either measure beyond its bound is 413 REQUEST_TOO_LARGE with the bound and both sizes. " +
			"A quote mark growing combined mark IDs and authors past " + docs.MaxAnchorSizeText() + " is also 413 REQUEST_TOO_LARGE.",
		Handler:  s.createIssueCommentV2,
		Resource: "comments", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: commentInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: commentWriteResponse{}, Advice: writeAdvice{}, Refusals: anchorRefusalAnswers()},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay:   replayRecovered(s, s.replayComment),
		Refusals: commentWriteRefusals(issueMissingRefusal, issueClosedRefusal, anchorDocumentMissingRefusal),
	}
})
