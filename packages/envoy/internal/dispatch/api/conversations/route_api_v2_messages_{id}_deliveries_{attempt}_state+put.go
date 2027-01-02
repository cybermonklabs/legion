package conversations

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/messages/{id}/deliveries/{attempt}/state", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.AcceptForbidden}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "The attempt's session records that it took the message as its user's own turn, " +
			"under a bearer credential, the session naming itself in actor: a cookie caller and another " +
			"session's attempt are 403 ACCEPT_FORBIDDEN, and 503 ENVOY_UNAVAILABLE where the Envoy listener does not say " +
			"whether that session replaced the message's. One compare-and-set: only a direct message to " +
			"that session, on no issue, neither a broadcast's copy nor a reply in a broadcast's thread, in a thread whose " +
			"root targets it (409 ACCEPT_NOT_DIRECT), that a person wrote (409 ACCEPT_NOT_WRITTEN_BY_PERSON) themselves, " +
			"not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as a Send or an Aside (409 " +
			"ACCEPT_NOT_ASIDE_OR_STEER); only the message's latest attempt (409 ACCEPT_SUPERSEDED), when no other attempt of it " +
			"was accepted before (409 ACCEPT_ALREADY_ACCEPTED), which a person requested (409 " +
			"ACCEPT_NOT_REQUESTED_BY_PERSON), that person being the message's author (409 " +
			"ACCEPT_NOT_REQUESTED_BY_AUTHOR), which did not fail (409 ACCEPT_FAILED; a pending, sent or queued attempt is " +
			"taken). Dispatch accepts a qualifying attempt within one minute of the delivery request. For an older attempt, " +
			"first_handling and Idempotency-Key must match the listener's record of this attempt's first handoff to this " +
			"session. Dispatch must verify that handoff occurred within the past minute. " + acceptWaitDescription +
			"Connected-only deliveries " +
			"(connected_only) and model or thinking switches expire one minute after the delivery request. Dispatch refuses " +
			"an older attempt without eligible proof (409 ACCEPT_STALE). An attempt a Stop of the session withdrew that " +
			"passes every check above is 409 ACCEPT_WITHDRAWN. A session that reports the message as saved says that its " +
			"conversation already has it: the same checks hold, but no time limit, and first_handling is not read. Answers the attempt with accepted_at and accepted_as " +
			"and the message's stored body; leaves the attempt's state to the send, and appends comment.accepted. The " +
			"session that accepted the attempt gets 200 for each repeat, which writes nothing: the first answer again under " +
			"the first request's Idempotency-Key, and under another key, or under none, the attempt and the body with " +
			"already_accepted true. A caller that got the first answer then carries nothing out. The accept that is " +
			"recorded puts envoy_stored_at and plugin_receipt_to_accept_ms in the request log; where either is absent or is " +
			"not a value its schema takes, the log gets neither and the accept is not refused. 400 STATE_INVALID " +
			"for any other state, 404 MESSAGE_NOT_FOUND, 404 DELIVERY_NOT_FOUND for an attempt the message does not have, " +
			"and so for one that is not a whole number from 1 to 2147483647 (the largest attempt the store holds).",
		Handler:  (&Server{Server: s}).putDeliveryStateV2,
		Resource: "state", Kind: routing.KindState,
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
			"accepted": reflect.TypeFor[AcceptDeliveryStateInput](),
			"saved":    reflect.TypeFor[AcceptDeliveryStateInput](),
		}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: AcceptedMessageDeliveryV2{}},
		Scope: core.ScopeSessionForAPI,
		IDs:   v2MessageIDs(), AuthorizeStoredSuccess: (&Server{Server: s}).admitsStoredTake,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, deliveryMissingRefusal, core.EnvoyUnreachableRefusal,
			{Condition: apicode.AcceptNotTheRecipient, Code: apicode.AcceptForbidden},
			{Condition: apicode.AcceptOfIndirectMessage, Code: apicode.AcceptNotDirect},
			{Condition: apicode.AcceptOfMessageNoPersonWrote, Code: apicode.AcceptNotWrittenByPerson},
			{Condition: apicode.AcceptOfAgentWrittenMessage, Code: apicode.AcceptWrittenByAgent},
			{Condition: apicode.AcceptOfOtherMode, Code: apicode.AcceptNotAsideOrSteer},
			{Condition: apicode.AcceptOfOlderAttempt, Code: apicode.AcceptSuperseded},
			{Condition: apicode.AcceptAfterAccept, Code: apicode.AcceptAlreadyAccepted},
			{Condition: apicode.AcceptOfAttemptNoPersonAsked, Code: apicode.AcceptNotRequestedByPerson},
			{Condition: apicode.AcceptOfAttemptAnotherAsked, Code: apicode.AcceptNotRequestedByAuthor},
			{Condition: apicode.AcceptOfFailedAttempt, Code: apicode.AcceptFailed},
			{Condition: apicode.AcceptOfStaleAttempt, Code: apicode.AcceptStale},
			{Condition: apicode.AcceptOfWithdrawnAttempt, Code: apicode.AcceptWithdrawn},
		},
	}
})
