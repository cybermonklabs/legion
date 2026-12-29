package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/messages/{id}/deliveries/{attempt}/state", Caller: callerRule{Kind: callerBearer, Refusal: apicode.AcceptForbidden}, Versions: onlyV2,
		Sight: sightPath,
		Description: "The attempt's session records that it took the message as its user's own turn, " +
			"under a bearer credential, the session naming itself in actor: a cookie caller and another " +
			"session's attempt are 403 ACCEPT_FORBIDDEN. One compare-and-set: only a direct message to " +
			"that session, on no issue, neither a broadcast's copy nor a reply in a broadcast's thread, in a thread whose " +
			"root targets it (409 ACCEPT_NOT_DIRECT), that a person wrote (409 ACCEPT_NOT_WRITTEN_BY_PERSON) themselves, " +
			"not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as a Send or an Aside (409 " +
			"ACCEPT_NOT_ASIDE_OR_STEER); only the message's latest attempt (409 ACCEPT_SUPERSEDED), when no attempt of it " +
			"was accepted before (409 ACCEPT_ALREADY_ACCEPTED), which a person requested (409 " +
			"ACCEPT_NOT_REQUESTED_BY_PERSON), that person being the message's author (409 " +
			"ACCEPT_NOT_REQUESTED_BY_AUTHOR), which did not fail (409 ACCEPT_FAILED; a pending, sent or queued attempt is " +
			"taken). Dispatch accepts a qualifying attempt within one minute of the delivery request. For an older attempt, " +
			"first_handling and Idempotency-Key must match the listener's record of this attempt's first handoff to this " +
			"session. Dispatch must verify that handoff occurred within the past minute. Connected-only deliveries " +
			"(connected_only) and model or thinking switches expire one minute after the delivery request. Dispatch refuses " +
			"an older attempt without eligible proof (409 ACCEPT_STALE). Answers the attempt with accepted_at and accepted_as " +
			"and the message's stored body; leaves the attempt's state to the send, and appends message.accepted. " +
			"write_receipt required promises the session's receipt: the attempt answers write_receipt pending and " +
			"write_receipt_at. Any other string is 400 WRITE_RECEIPT_INPUT, and null is the member left out. A build that " +
			"predates receipts ignores the member and answers no write_receipt, so a caller counts on a receipt only where " +
			"the answer says pending. An accept without it leaves write_receipt null, which says nothing of whether the " +
			"session has the message. The same session accepting an attempt it already accepted answers 200 the same and " +
			"writes nothing when the repeat leaves write_receipt out or the attempt already holds a receipt; a repeat " +
			"that adds required to an accept made without it, while the attempt holds no receipt, is 409 " +
			"ACCEPT_ALREADY_ACCEPTED. {state: written}, from the " +
			"session that accepted the attempt, records that the message's row is " +
			"saved in its conversation, never only that its host took it: write_receipt written at write_receipt_at, " +
			"whether or not the accept promised it, appends message.written, and answers as the accept does. " +
			"{state: not_written}, from that session too, records that the session found the row not in its " +
			"conversation, as it ends or as it starts again: write_receipt not_written, the same way. A receipt only goes " +
			"forward: written and not_written replace pending, or unconfirmed, which Dispatch sets when it finds the " +
			"session gone with the promise open, and nothing replaces either of them. A receipt that does not move it " +
			"answers 200 the attempt as stored and writes nothing. A receipt for an attempt no session accepted is 409 " +
			"WRITE_RECEIPT_UNACCEPTED, and one from another session 403 ACCEPT_FORBIDDEN; a build that predates receipts " +
			"answers it 400 STATE_INVALID. 400 STATE_INVALID " +
			"for any other state, 404 MESSAGE_NOT_FOUND, 404 DELIVERY_NOT_FOUND for an attempt the message does not have, " +
			"and so for one that is not a whole number from 1 to 2147483647 (the largest attempt the store holds).",
		Handler:  s.putDeliveryStateV2,
		Resource: "state", Kind: kindState,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"accepted":    acceptDeliveryStateInput{},
			"written":     writtenDeliveryStateInput{},
			"not_written": notWrittenDeliveryStateInput{},
		}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession,
		IDs:   v2MessageIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, messageMissingRefusal, deliveryMissingRefusal,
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
			{Condition: apicode.WriteReceiptPromiseUnknown, Code: apicode.WriteReceiptInput},
			{Condition: apicode.WriteReceiptOfUnacceptedAttempt, Code: apicode.WriteReceiptUnaccepted},
			{Condition: apicode.WriteReceiptNotTheAccepter, Code: apicode.AcceptForbidden},
		},
	}
})
