package conversations

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/comments/{id}/deliveries/{attempt}/state", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.AcceptForbidden}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "The attempt's session records that it took a direct post as its user's own turn, under a bearer " +
			"credential, the session naming itself in actor, with the plugin's timing fields envoy_stored_at and " +
			"plugin_receipt_to_accept_ms where it has them, and first_handling, the token of the listener's record of the " +
			"attempt's first handoff to the session: a cookie caller and another session's attempt are 403 " +
			"ACCEPT_FORBIDDEN, and 503 ENVOY_UNAVAILABLE where the Envoy listener does not say whether that session " +
			"replaced the post's. One compare-and-set: only a post of a direct conversation written to that session " +
			"itself, its one mention session:<id>, on no issue and no document, neither a broadcast's copy nor in a " +
			"copy's thread (409 ACCEPT_NOT_DIRECT), that a person wrote (409 ACCEPT_NOT_WRITTEN_BY_PERSON) themselves, not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as a Send " +
			"or an Aside (409 ACCEPT_NOT_ASIDE_OR_STEER); only the post's latest attempt to that session (409 " +
			"ACCEPT_SUPERSEDED), when no attempt of it was accepted before (409 ACCEPT_ALREADY_ACCEPTED), which a person " +
			"requested (409 ACCEPT_NOT_REQUESTED_BY_PERSON), that person being the post's author (409 " +
			"ACCEPT_NOT_REQUESTED_BY_AUTHOR), which did not fail (409 ACCEPT_FAILED). Dispatch takes a qualifying attempt " +
			"within one minute of the delivery request. For an older attempt, first_handling and Idempotency-Key must " +
			"match the listener's record of this attempt's first handoff to this session, and that handoff must have " +
			"occurred within the past minute. " + acceptWaitDescription +
			"Connected-only deliveries (connected_only) and model or thinking switches " +
			"expire one minute after the delivery request. Dispatch refuses an older attempt without eligible proof (409 " +
			"ACCEPT_STALE). An attempt a Stop of the session withdrew that passes every check above is 409 " +
			"ACCEPT_WITHDRAWN. A session that reports the post as saved says that its conversation already has it: the " +
			"same checks hold, but no time limit, and first_handling is not read, and the take also stores the write " +
			"receipt written and appends comment.written. Answers the attempt with accepted_at and accepted_as and the " +
			"post's stored body under comment_id, and appends comment.accepted. write_receipt required on a take " +
			"(accepted) promises the session's write receipt: the take stores and answers write_receipt pending with " +
			"write_receipt_at. Any other value is 400 INVALID_INPUT, and null is the member left out. A take without it " +
			"leaves write_receipt null, which says nothing of whether the session saved the post; a build that predates " +
			"receipts ignores the member and answers no write_receipt, so a caller counts on a receipt only where the " +
			"answer says pending. {state: written}, from the session that took the attempt, is its write receipt: the " +
			"post's row is saved in the session's conversation, never only that its host took it. It stores " +
			"write_receipt written at write_receipt_at, whether or not the take promised it, appends comment.written, and " +
			"answers as the take does. {state: not_written}, from that session too, is its word that the post's row is " +
			"not in its conversation: write_receipt not_written, the same way. A receipt only goes forward: written and " +
			"not_written replace pending or unconfirmed, nothing replaces either of them, and a receipt that does not " +
			"move the attempt answers 200 the attempt as stored and writes nothing. Dispatch sets unconfirmed on a " +
			"promise still pending five minutes after the take once the listener answers that the session is gone or " +
			"holds no entry of it: the session may have saved the row and ended before its receipt was stored, so " +
			"unconfirmed never says that the post is not in its conversation. A receipt for an attempt no session took " +
			"is 409 WRITE_RECEIPT_UNACCEPTED, and one from another session 403 ACCEPT_FORBIDDEN; a build that predates " +
			"a receipt's state answers it 400 STATE_INVALID. A repeat of a take or a receipt under its Idempotency-Key " +
			"gets the first answer; a take under another key answers 409 ACCEPT_ALREADY_ACCEPTED until the plugins read " +
			"already_accepted. An attempt the post does not have is 404 DELIVERY_NOT_FOUND. A process of a build that " +
			"has no such route answers it as no route.",
		Handler:     (&Server{Server: s}).takeCommentDelivery,
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "state", Kind: core.KindStateForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{
			"accepted":    reflect.TypeFor[CommentTakeInput](),
			"saved":       reflect.TypeFor[AcceptDeliveryStateInput](),
			"written":     reflect.TypeFor[CommentWriteReceiptInput](),
			"not_written": reflect.TypeFor[CommentWriteReceiptInput](),
		}},
		Shape:          core.RouteShape{Status: http.StatusOK, Response: core.AcceptedCommentDelivery{}},
		Scope:          core.ScopeSessionForAPI,
		IDs:            V2CommentIDs(),
		SessionOwnsKey: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, deliveryMissingRefusal, core.EnvoyUnreachableRefusal,
			core.ValueInvalidRefusal,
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
			{Condition: apicode.WriteReceiptOfUnacceptedAttempt, Code: apicode.WriteReceiptUnaccepted},
			{Condition: apicode.WriteReceiptNotTheAccepter, Code: apicode.AcceptForbidden},
		},
	}
})
