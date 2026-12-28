package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/replies", Caller: callerRule{Kind: callerBearer, Refusal: apicode.ReplyForbidden}, Versions: onlyV2,
		Sight: sightPath,
		Description: "The targeted session's answer to one delivery attempt of a message, " +
			"under a bearer credential: the session names itself in actor, and the attempt must be " +
			"its own; a cookie caller, an attempt that is not its own and a body naming neither or both of body and " +
			"error are 403 REPLY_FORBIDDEN. For an attempt sent for a route to a role (role:<name>), the role's live " +
			"holder, as the Envoy listener names it, may answer it too; for one sent to a session (session:<id>), so " +
			"may a session the listener names as having replaced the attempt's session, which it handed that " +
			"session's unread messages. A listener that does not answer is 503 ENVOY_UNAVAILABLE, and a failed read " +
			"of the attempt is 500, never a refusal. A body is posted as the " +
			"session's reply in the message's " +
			"conversation, its in_reply_to_block naming one block of the message it answers, and marks the attempt sent; " +
			"answers 201 the reply and appends message.answered. Once the attempt is answered, follow_up=true posts other " +
			"text as the session's follow-up, threaded under its first reply (201); with follow_up=false (the default), or " +
			"with text the session already posted there, nothing is posted and the stored message answers 200 marked " +
			"duplicate. An error on an attempt not yet answered marks it failed and answers 200 the attempt; an error " +
			"with reason transcript_unread, which says whether the session has the message cannot be told, instead " +
			"keeps the attempt's state, expiry and held report, stores the reason and answers 200 the attempt with " +
			"reply_reason; an error on an answered attempt posts nothing and answers 200 the stored reply marked " +
			"duplicate, except that an error with reason transcript_unread from the session that accepted the " +
			"attempt, which no Stop withdrew, whose stored reply is that same session's moved-Send reply, replaces " +
			"that reply: the attempt names no reply, stores the reason and appends its message.delivery receipt, " +
			"and the route answers 200 the attempt with reply_reason. A body with " +
			"follow_up=true and no command_outcome that names attempt 1, where attempt 1 is one a Stop withdrew or " +
			"another session's attempt it may not answer, is answered on one of the session's later attempts of the " +
			"message, where it has one: the one it accepted that no Stop withdrew, else its latest that no Stop " +
			"withdrew, else its latest. Every other reply is answered on the attempt it names. An older dispatch " +
			"message --in-reply-to names attempt 1 with follow_up, " +
			"whatever attempt the session received, and a plugin's second answer to attempt 1 also carries " +
			"follow_up: nothing in the request tells them apart, so both are answered this way. The CLI names " +
			"its session's own attempt, chosen by the same rule from its read of the message, and attempt 1 only " +
			"where that read finds none. A person's retry after a Stop opens the later attempt, to the same " +
			"session or to the one the message's route reaches at the retry. A reply to attempt 1 from the role's live " +
			"holder, or from a session that replaced attempt 1's session, is answered on attempt 1 where no Stop " +
			"withdrew it. A body or an error on " +
			"an attempt a Stop withdrew first posts nothing, stores no command outcome, appends no event and answers " +
			"200 the attempt. " +
			"404 MESSAGE_NOT_FOUND " +
			"for an id no message has, or an attempt of 1 or more it does not have; an attempt below 1 is 403 " +
			"REPLY_FORBIDDEN. " + replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Handler:  s.replyMessageV2,
		Resource: "replies", Kind: kindCollection, Key: "{id}",
		Query: messageRepliesV2Query{},
		Body:  requestBody{Kind: bodyJSON, Type: messageReplyInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: replyRead{},
			Also: []routeAnswer{
				{Status: http.StatusOK, Body: replyRead{}},
				{Status: http.StatusOK, Body: model.MessageDelivery{}},
			},
		},
		Scope:  scopeSession,
		IDs:    v2MessageIDs(),
		Reread: (*server).rereadMessageReply,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, messageMissingRefusal, replyNotRecipientRefusal, envoyUnreachableRefusal,
			messageInputRefusal, messageInvalidRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal, postDeletedRefusal,
			targetMissingRefusal, quoteAmbiguousRefusal,
		},
	}
})
