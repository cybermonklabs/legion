package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1MessagesIdReply = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/reply",
	Caller:  core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.ReplyForbidden, Answers: routing.AnswersWithWords},
	Sight:   core.SightPathForAPI,
	Description: "Reply to a message delivery or report a delivery error. An error in the exact words that Dispatch writes for an attempt a Retry in another mode replaced is 400 INVALID_MESSAGE. A failed read of the attempt is 500. Once the attempt is answered, ?follow_up=true posts other text as the session's follow-up, threaded under its first reply; with follow_up=false or absent, or with text the session already posted there, nothing is posted and the stored message comes back marked duplicate. Any other follow_up is 400 MESSAGE_INPUT. A reply, never a follow-up, names one block of message {id} in in_reply_to_block. " +
		core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + "\n\n" + deliveryCallbackDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).replyMessage(arg0, arg1)
	},
	Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: s}).rereadMessageReply(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/messages/{id}/replies"),
	WriteClass: core.ScopeSessionForAPI,
	Delegation: core.DelegationMessageReplyForAPI,
	ID:         &core.IdRoute{Kind: "comment", NotFound: apicode.MessageNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.ReplyRead{}, Request: MessageReplyInput{}, Params: messageReplyQuery{},
		Also: []core.RouteAnswer{
			{Status: http.StatusOK, Body: core.ReplyRead{}},
			{Status: http.StatusOK, Body: model.MessageDelivery{}},
			{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
		},
	},
})
