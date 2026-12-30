package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerRecordsReachedSession, store.OwnerStatesDerivedGraph, store.OwnerAnswersReceivedMessage},
		Method:     http.MethodPost, Pattern: "/messages/{id}/replies", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.ReplyForbidden}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, SendsOnLaterPost: true,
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
			"duplicate. An error on an attempt not yet answered marks it failed and answers 200 the attempt; an error on " +
			"an answered attempt posts nothing and answers 200 the stored reply marked duplicate. 404 MESSAGE_NOT_FOUND " +
			"for an id no message has, or an attempt of 1 or more it does not have; an attempt below 1 is 403 " +
			"REPLY_FORBIDDEN. " + laterPostDescription + " " + core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Handler:  (&server{Server: s}).replyMessageV2,
		Resource: "replies", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query: messageRepliesV2Query{},
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: messageReplyInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.ReplyRead{},
			Also: []core.RouteAnswer{
				{Status: http.StatusOK, Body: core.ReplyRead{}},
				{Status: http.StatusOK, Body: model.MessageDelivery{}},
			},
		},
		Scope: core.ScopeSessionForAPI,
		IDs:   v2MessageIDs(),
		Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&server{Server: apiMoveServer}).rereadMessageReply(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.MessageMissingRefusal, laterPostRefusal, replyNotRecipientRefusal, core.EnvoyUnreachableRefusal,
			core.MessageInputRefusal, core.MessageInvalidRefusal, core.ValuePastBoundRefusal, core.BodyDecisionBlockRefusal, core.PostDeletedRefusal,
			core.TargetMissingRefusal, core.QuoteAmbiguousRefusal,
		},
	}
})
