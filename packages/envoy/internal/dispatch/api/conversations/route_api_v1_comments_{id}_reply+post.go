package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments/{id}/reply",
	Caller:  routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.ReplyForbidden},
	Sight:   routing.SightPath,
	Description: "Reply to a comment delivery or report a delivery error. A failed read of the mention is 500. A reply names one block of comment {id} in reply_to_block. " +
		core.CommentQuoteDescription() + "\n\n" + deliveryCallbackDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).replyComment(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: s}).rereadCommentReply(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/comments/{id}/replies"),
	WriteClass: routing.ScopeProject,
	Delegation: routing.DelegationCommentReply,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: conversationkit.CommentWriteResponse{}, Request: commentReplyInput{},
		Also: []routing.StatusBody{
			{Status: http.StatusOK, Body: model.Comment{}},
			{Status: http.StatusOK, Body: model.CommentDelivery{}},
		},
	},
})
