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
	Sight:   sightPath,
	Description: "Reply to a message delivery or report a delivery error. A failed read of the attempt is 500. Once the attempt is answered, ?follow_up=true posts other text as the session's follow-up, threaded under its first reply; with follow_up=false or absent, or with text the session already posted there, nothing is posted and the stored message comes back marked duplicate. Any other follow_up is 400 MESSAGE_INPUT. An error with reason transcript_unread from the session that accepted the attempt, which no Stop withdrew, whose stored reply is that same session's moved-Send reply, replaces that reply: the attempt names no reply, stores the reason and appends its message.delivery receipt, and the route answers 200 the attempt with reply_reason. A body with ?follow_up=true and no command_outcome that names attempt 1, where attempt 1 is one a Stop withdrew or another session's attempt it may not answer, is answered on one of the session's later attempts of the message, where it has one: the one it accepted that no Stop withdrew, else its latest that no Stop withdrew, else its latest. Every other reply is answered on the attempt it names. An older dispatch message --in-reply-to names attempt 1 with follow_up, whatever attempt the session received, and a plugin's second answer to attempt 1 also carries follow_up: nothing in the request tells them apart, so both are answered this way. The CLI names its session's own attempt, chosen by the same rule from its read of the message, and attempt 1 only where that read finds none. A person's retry after a Stop opens the later attempt, to the same session or to the one the message's route reaches at the retry. A reply to attempt 1 from the role's live holder, or from a session that replaced attempt 1's session, is answered on attempt 1 where no Stop withdrew it. A body or an error on an attempt a Stop withdrew first posts nothing, stores no command outcome, appends no event and answers 200 the attempt. A reply, never a follow-up, names one block of message {id} in in_reply_to_block. " +
		replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + "\n\n" + deliveryCallbackDescription,
	Handler:    (*server).replyMessage,
	Successor:  successorIs(http.MethodPost, "/messages/{id}/replies"),
	WriteClass: scopeSession,
	Delegation: delegationMessageReply,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: replyRead{}, Request: messageReplyInput{}, Params: messageReplyQuery{},
		// An attempt already answered is answered the stored reply, 200, marked duplicate
		// when nothing was posted; an error report, and any answer to an attempt a Stop
		// withdrew first, answers the attempt itself. A reply to a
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
