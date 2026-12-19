package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/reply",
	Auth:    authBearer,
	Description: "Reply to a message delivery or report a delivery error. A failed read of the attempt is 500. Once the attempt is answered, ?follow_up=true posts other text as the session's follow-up, threaded under its first reply; with follow_up=false or absent, or with text the session already posted there, nothing is posted and the stored message comes back marked duplicate. Any other follow_up is 400 MESSAGE_INPUT. A reply, never a follow-up, names one block of message {id} in in_reply_to_block. " +
		replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + "\n\n" + deliveryCallbackDescription,
	Handler: (*server).replyMessage,
	// A plugin's generated reply is recorded exempt_generated on this route and on POST
	// /api/v1/comments/{id}/reply alone; /api/v2's replies take the header as no mark.
	Writing:    writingRoute{Reader: readerMessageReply, Access: rulesTargetCheck{kind: rulesMessageReply}, Generated: true},
	Successor:  successorIs(http.MethodPost, "/messages/{id}/replies"),
	WriteClass: scopeSession,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: replyRead{}, Request: messageReplyInput{}, Params: messageReplyQuery{},
		// An attempt already answered is answered the stored reply, 200, marked duplicate
		// when nothing was posted; an error report answers the attempt itself. A reply to a
		// definition's side question names the definition and answers its id, the side
		// question's state and the answer the definition keeps, 202 (answerDefinitionFrame):
		// a deployed client's messageReply reads that id and body as its row.
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: replyRead{}},
			{Status: http.StatusOK, Body: model.MessageDelivery{}},
			{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
		},
	},
})
