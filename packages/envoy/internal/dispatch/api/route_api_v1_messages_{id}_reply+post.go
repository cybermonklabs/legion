package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var routePostV1MessagesIdReply = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/reply", SendsOnLaterPost: true,
	Caller: callerRule{Kind: callerBearer, Refusal: apicode.ReplyForbidden},
	Sight:  sightPath,
	Description: "Reply to a message delivery or report a delivery error. An error in the exact words that Dispatch writes for an attempt a Retry in another mode replaced is 400 INVALID_MESSAGE. A failed read of the attempt is 500. Once the attempt is answered, ?follow_up=true posts other text as the session's follow-up, threaded under its first reply; with follow_up=false or absent, or with text the session already posted there, nothing is posted and the stored message comes back marked duplicate. Any other follow_up is 400 MESSAGE_INPUT. " + laterPostDescription + " A reply, never a follow-up, names one block of message {id} in in_reply_to_block. " +
		replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + "\n\n" + deliveryCallbackDescription,
	Handler:    (*server).replyMessage,
	Reread:     (*server).rereadMessageReply,
	Successor:  successorIs(http.MethodPost, "/messages/{id}/replies"),
	WriteClass: scopeSession,
	Delegation: delegationMessageReply,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: replyRead{}, Request: messageReplyInput{}, Params: messageReplyQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: replyRead{}},
			{Status: http.StatusOK, Body: model.MessageDelivery{}},
			{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
		},
	},
})
