package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const deliveryCallbackDescription = "The comment and message delivery callbacks accept a reply or error from the attempt's session. " +
	"For a role delivery, they also accept the live holder identified by the listener's GET /v1/roles/<role> lookup. " +
	"The listener transfers unread role deliveries to the next holder. " +
	"For a direct message or session mention, GET /v1/sessions/<session>/successors can identify a replacement session. " +
	"The listener follows the chain of replacements that last registered under the same principal. " +
	"Transferred unread messages keep their delivery identity. " +
	"A broker token that proves a successor session must also act for the principal named by the listener. " +
	"A replacement that uses a different principal cannot answer the earlier principal's deliveries as a successor. " +
	"That principal includes the token's kind and scope. " +
	"A person's project token cannot answer a delivery as a successor of that person's own session. " +
	"A Dispatch sign-in's principal is consented:<person>:<sign-in>, not person:<person>. " +
	"A Dispatch sign-in can answer as a successor only for the same sign-in, not the person's own session or a different sign-in. " +
	"The listener discloses principal only to the verified ENVOY_DISPATCH_PRINCIPAL. " +
	"It names no successor while the known-session bucket is not open. " +
	"A bearer credential that proves no session can name the attempt's own session in actor without a principal comparison. " +
	"Examples include the shared agent token, a personal token and a service-account token. " +
	"Dispatch checks the listener before the callback transaction when the reply names a different session. " +
	"An unanswered lookup returns 503 ENVOY_UNAVAILABLE. " +
	"An unauthorized session, including a role holder that is not live, receives 403 REPLY_FORBIDDEN. " +
	"An answer to a direct post goes to its conversation alone: one that names mentions stores nothing and is 400, " +
	"MENTION_INPUT at a comment callback and MESSAGE_INPUT at a message callback. " +
	"A repeated reply returns the first stored reply, marked duplicate. With follow_up=true a callback can instead post under that first reply."

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments/{id}/reply",
	Caller:  callerRule{Kind: callerBearer, Refusal: apicode.ReplyForbidden},
	Sight:   sightPath,
	Description: "Reply to a comment delivery or report a delivery error. A failed read of the mention is 500. A reply names one block of comment {id} in reply_to_block. " +
		replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " " + definitionAnswerDescription + "\n\n" + deliveryCallbackDescription,
	Handler:     (*server).replyComment,
	GoingExempt: goingWriteNoToolYet,
	Reread:      (*server).rereadCommentReply,
	Successor:   successorIs(http.MethodPost, "/comments/{id}/replies"),
	WriteClass:  scopeProject,
	Delegation:  delegationCommentReply,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentReplyInput{}, Params: messageReplyQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: commentReplyRead{}},
			{Status: http.StatusOK, Body: model.CommentDelivery{}},
			{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
		},
	},
})
