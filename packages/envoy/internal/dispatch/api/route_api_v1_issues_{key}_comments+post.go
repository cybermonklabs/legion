package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/comments",
	Auth:    authAny,
	Description: "Comment on an issue, a document quote, or an ask. A reply names the comment it answers in reply_to, and one block of it in reply_to_block; with ask_id in place of reply_to, reply_to_block names one part of that ask. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. " + commentPartiesDescription +
		" Create a comment, thread reply or suggestion. A comment anchor uses the same quote or mark_id forms " +
		"as an ask. A reply uses its root’s anchor and cannot supply a separate anchor. reply_to_block names " +
		"a block of the comment in reply_to, even if that comment is in an ask thread. If reply_to_block is " +
		"set, provide reply_to or ask_id. A missing target field or a block or part the target no longer has " +
		"returns 400 INVALID_COMMENT. On POST /api/v1/comments/{id}/reply, reply_to_block names a block of " +
		"comment {id}, not a part of an ask. The same quote fields apply on POST /api/v1/comments/{id}/reply " +
		"and POST /api/v1/artifacts/{id}/comments. A block quote ambiguity does not include candidate ranges. " +
		"A reply to a deleted comment returns 409 POST_DELETED. The handler checks the target under the owner " +
		"lock before looking for the named block. A reply that predates the deletion keeps its body and " +
		"place. The comment and message delivery callbacks accept a reply or error from the attempt’s " +
		"session. For a role delivery, they also accept the live holder identified by the listener’s GET " +
		"/v1/roles/<role> lookup. The listener transfers unread role deliveries to the next holder. For a " +
		"session delivery, the listener’s GET /v1/sessions/<session>/successors can authorize a replacement " +
		"session. The listener follows the chain of replacements that registered under the same principal. " +
		"Transferred unread messages keep their delivery identity. A broker token that proves a successor " +
		"session must also act for the principal named by the listener. That principal includes the token’s " +
		"kind and scope. A project token cannot answer a person’s own deliveries. A Dispatch sign-in can " +
		"answer only for the same sign-in, not the person’s own session or a different sign-in. The listener " +
		"discloses the successor principal only to the verified ENVOY_DISPATCH_PRINCIPAL. It reports no " +
		"successor while the known-session store is unavailable. A credential that proves no session can name " +
		"the attempt’s own session in actor without a principal comparison. The listener lookup runs before " +
		"the callback transaction when the callback does not name the attempt’s own session. An unavailable " +
		"lookup returns 503 ENVOY_UNAVAILABLE. An unauthorized session, including a role holder that is not " +
		"live, receives 403 REPLY_FORBIDDEN. A second callback returns the first stored reply. A message " +
		"callback with follow_up can instead post a reply under that first reply. A document margin holds at " +
		"most 256 KiB per record and 1 MiB overall. A record contains the comment and its replies or the " +
		"suggestion and its replacement. A write that exceeds either limit and increases its size returns 413 " +
		"CAP_EXCEEDED with the bound and both sizes. A quote mark returns 413 CAP_EXCEEDED if it increases " +
		"mark IDs and authors past the document’s 1 MiB mark limit.",
	Handler:    (*server).createComment,
	Successor:  successorIs(http.MethodPost, "/issues/{key}/comments"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentInput{}, Advice: writeAdvice{},
	},
})
