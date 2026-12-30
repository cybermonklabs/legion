package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	"A repeated reply returns the first stored reply. A message callback with follow_up can instead post under that first reply."

var _ = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentWork, store.OwnerRecordsReachedSession, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/comments/{id}/reply",
	Caller:     core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.ReplyForbidden},
	Sight:      core.SightPathForAPI,
	Description: "Reply to a comment delivery or report a delivery error. A failed read of the mention is 500. A reply names one block of comment {id} in reply_to_block. " +
		core.ReplyQuoteDescription("reply_to_block", "INVALID_COMMENT") + "\n\n" + deliveryCallbackDescription,
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).replyComment(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&server{Server: apiMoveServer}).rereadCommentReply(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/comments/{id}/replies"),
	WriteClass: core.ScopeProjectForAPI,
	Delegation: core.DelegationCommentReplyForAPI,
	ID:         &core.IdRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Request: commentReplyInput{},
		Also: []core.RouteAnswer{
			{Status: http.StatusOK, Body: model.Comment{}},
			{Status: http.StatusOK, Body: model.CommentDelivery{}},
		},
	},
})
