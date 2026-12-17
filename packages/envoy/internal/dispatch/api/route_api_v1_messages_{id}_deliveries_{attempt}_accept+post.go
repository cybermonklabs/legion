package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries/{attempt}/accept",
	Auth:        authBearer,
	Description: "The attempt's session reserves a person's own direct Send or Aside as its user's turn; actor must name that session (403 ACCEPT_FORBIDDEN for another's attempt). " + deliveryKeyedAuthText + " A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND. Fresh acceptance requires a direct message to that session, on no issue and in no broadcast thread (409 ACCEPT_NOT_DIRECT), written by a person (409 ACCEPT_NOT_WRITTEN_BY_PERSON), not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as Send or Aside (409 ACCEPT_NOT_ASIDE_OR_STEER), on the latest attempt (409 ACCEPT_SUPERSEDED), with no earlier acceptance (409 ACCEPT_ALREADY_ACCEPTED), requested by a person (409 ACCEPT_NOT_REQUESTED_BY_PERSON) who is its author (409 ACCEPT_NOT_REQUESTED_BY_AUTHOR), not failed (409 ACCEPT_FAILED), within the last minute (409 ACCEPT_STALE), but for the late accept handled=before_receipts states. Without write_receipt, acceptance sets no receipt metadata and no deadline, and a repeat is 409 ACCEPT_ALREADY_ACCEPTED. With write_receipt=required, acceptance requests native-write evidence: the attempt carries write_receipt=pending and, only while unanswered, a stored deadline; the same session's repeat answers 200 its existing acceptance without upgrading legacy metadata. Other write_receipt values are 400 MESSAGE_INPUT. With handoff=required beside write_receipt=required, the session also records its handoff of the Send (the handoffs route) before it happens, and the attempt carries handoff=pending; handoff=required without write_receipt=required, or any other handoff value, is 400 MESSAGE_INPUT. With handled=before_receipts beside write_receipt=required, the session states that its earlier plugin, a release before write receipts, recorded the attempt handled and never accepted it: such an accept is taken past the minute where nothing answered the attempt (no withdrawal, no stored reply and no error reply's reason), and is 409 ACCEPT_STALE past the minute where anything did; every other check holds as for any accept. handled=before_receipts without write_receipt=required, or any other handled value, is 400 MESSAGE_INPUT. The deadline is accepted_at plus ENVOY_SESSION_GONE_HORIZON, and a positive receipt (the written route), host failure, stored reply or withdrawal before it cancels it. Once it is due, Dispatch asks the listener for the session: a live or unresponsive session, or a lookup that fails, leaves the attempt as it is, and Dispatch asks again later. Once the listener reads the session gone, an attempt whose handoff is recorded keeps its state and its pending receipt, with no deadline, since the session may still hold the Send; otherwise Dispatch itself fails the attempt with write_receipt=unconfirmed and write_receipt_expired_at, the time it recorded that expiry; this is no refusal by the session, and the session may still receive the message if it resumes. A later positive receipt moves that attempt to sent, and a later host failure or stored reply replaces the expiry; each clears write_receipt_expired_at, so a failed attempt without it is not Dispatch's expiry, whatever its error says. A host failure or stored reply changes state, error or reply_id and leaves write_receipt as it stands, and a stored reply always wins: no expiry, receipt or later error replaces it. Answers 200 the attempt and stored body, with answered=true for a stored reply, host failure or withdrawal. Acceptance leaves state and the send's claim alone and appends message.accepted. Recovery and positive native-write confirmation use the separate recover and written routes.",
	Handler:     (*server).acceptDelivery,
	Successor:   successorIs(http.MethodPut, "/messages/{id}/deliveries/{attempt}/state"),
	// Answering a delivery belongs to the session the attempt was sent to, not to any project.
	WriteClass: scopeSession,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: acceptedDelivery{}, Request: acceptDeliveryInput{}, Params: acceptDeliveryQuery{},
	},
})
