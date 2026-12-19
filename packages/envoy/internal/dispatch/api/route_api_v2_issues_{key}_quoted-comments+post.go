package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/quoted-comments", Auth: authAny, Versions: onlyV2,
		Description: "Comment on a quote of one of the issue's documents, placed by the text it was read from: the comment " +
			"POST /api/v2/issues/{key}/comments writes, its anchor replaced by quoted, which starts a thread, so " +
			"reply_to, reply_to_block and ask_id are 400 INVALID_COMMENT. " + quotedAnchorDescription +
			" A quoted comment on a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes " +
			"nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: " +
			"a decision is a `decision` block in the spec." +
			" A deleted document is 410 ARTIFACT_DELETED, naming who deleted it and when; the refusal is not cached." +
			" A closed issue takes a quoted comment but refuses a suggestion, 409 ISSUE_CLOSED. Answers 201 the comment " +
			"with ask_waiting_on and advice beside it, as the comments route does; a repeat under its Idempotency-Key " +
			"answers the comment as it stands, its owed mentions sent again. 404 ISSUE_NOT_FOUND, and 404 NOT_FOUND " +
			"for an artifact that names no document of the issue.",
		Handler:  s.createIssueQuotedCommentV2,
		Resource: "quoted-comments", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: quotedCommentInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: commentWriteResponse{}, Advice: writeAdvice{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Replay:   replayRecovered(s, s.replayComment),
		Refusals: quotedCommentRefusals(issueMissingRefusal, issueClosedRefusal, anchorDocumentMissingRefusal, retiredDecisionsRefusal),
	}
})
