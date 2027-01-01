package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var RoutePostV1MessagesIdReply = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/reply",
	Caller:  core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.ReplyForbidden},
	Sight:   core.SightPathForAPI, SendsOnLaterPost: true,
	Description: "Reply to a message delivery or report a delivery error. An error in the exact words that Dispatch writes for an attempt a Retry in another mode replaced is 400 INVALID_MESSAGE. A failed read of the attempt is 500. Once the attempt is answered, ?follow_up=true posts other text as the session's follow-up, threaded under its first reply; with follow_up=false or absent, or with text the session already posted there, nothing is posted and the stored message comes back marked duplicate. Any other follow_up is 400 MESSAGE_INPUT. " + laterPostDescription + " A reply, never a follow-up, names one block of message {id} in in_reply_to_block. " +
		core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + "\n\n" + deliveryCallbackDescription,
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).replyMessage(arg0, arg1)
	},
	Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: apiMoveServer}).rereadMessageReply(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/messages/{id}/replies"),
	WriteClass: core.ScopeSessionForAPI,
	Delegation: core.DelegationMessageReplyForAPI,
	ID:         &core.IdRoute{Kind: "message", NotFound: apicode.MessageNotFound, OrDefinition: true},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: ReplyRead{}, Request: MessageReplyInput{}, Params: messageReplyQuery{},
		Also: []core.RouteAnswer{
			{Status: http.StatusOK, Body: ReplyRead{}},
			{Status: http.StatusOK, Body: model.MessageDelivery{}},
			{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
		},
	},
})
