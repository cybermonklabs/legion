package conversations

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/replies", Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.ReplyForbidden}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, SendsOnLaterPost: true,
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
			"duplicate. An error on an attempt not yet answered marks it failed and answers 200 the attempt; one in the exact " +
			"words that Dispatch writes for an attempt a Retry in another mode replaced is 400 INVALID_MESSAGE; an error on " +
			"an answered attempt posts nothing and answers 200 the stored reply marked duplicate. " +
			"{id} may also be the id of a definition whose side question went to the session. Nothing is posted then, and " +
			"the answer is 202 with the definition's id, a state and a body. The first body sent within " +
			fmt.Sprintf("%d seconds ", core.WholeDurationUnits(core.SideQuestionWait, time.Second)) +
			"of the definition's creation, or of the side question's send where Dispatch sent it only after that time or " +
			"after the writer's listener could not take an earlier send of it, is kept with the definition, and it and every call after it answer state " +
			"answered and that kept body. An error in that time, with no body kept, keeps nothing and answers state waiting " +
			"and an empty body. Once that time has passed with no body kept, a body or an error is 409 " +
			"DEFINITION_ANSWER_LATE. 404 MESSAGE_NOT_FOUND " +
			"for an id that names neither a message nor a definition whose side question went to the session, or an " +
			"attempt of 1 or more the message does not have; an attempt below 1 is 403 " +
			"REPLY_FORBIDDEN. " + laterPostDescription + " " + core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Handler:  (&Server{Server: s}).replyMessageV2,
		Resource: "replies", Kind: routing.KindCollection, Key: "{id}",
		Query: MessageRepliesV2Query{},
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: MessageReplyInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ReplyRead{},
			Also: []routing.StatusBody{
				{Status: http.StatusOK, Body: ReplyRead{}},
				{Status: http.StatusOK, Body: model.MessageDelivery{}},
				{Status: http.StatusAccepted, Body: definitionAnswerRead{}},
			},
		},
		Delegation: routing.DelegationMessageReply,
		Scope:      routing.ScopeSession,
		IDs:        &routing.IDRoute{Kind: "message", NotFound: apicode.MessageNotFound, OrDefinition: true},
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadMessageReply(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, laterPostRefusal, replyNotRecipientRefusal, core.EnvoyUnreachableRefusal,
			conversationkit.MessageInputRefusal, conversationkit.MessageInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal, core.PostDeletedRefusal,
			core.TargetMissingRefusal, core.QuoteAmbiguousRefusal, definitionLateRefusal,
		},
	}
})
