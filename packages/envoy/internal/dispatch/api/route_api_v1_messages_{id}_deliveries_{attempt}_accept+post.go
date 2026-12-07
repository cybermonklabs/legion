package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries/{attempt}/accept",
	Auth:        authBearer,
	Description: "The attempt's session reserves a person's own direct Send or Aside as its user's turn; actor must name that session (403 ACCEPT_FORBIDDEN for another's attempt). A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND. Fresh acceptance requires a direct message to that session, on no issue and in no broadcast thread (409 ACCEPT_NOT_DIRECT), written by a person (409 ACCEPT_NOT_WRITTEN_BY_PERSON), not an agent for them (409 ACCEPT_WRITTEN_BY_AGENT), sent as Send or Aside (409 ACCEPT_NOT_ASIDE_OR_STEER), on the latest attempt (409 ACCEPT_SUPERSEDED), with no earlier acceptance (409 ACCEPT_ALREADY_ACCEPTED), requested by a person (409 ACCEPT_NOT_REQUESTED_BY_PERSON) who is its author (409 ACCEPT_NOT_REQUESTED_BY_AUTHOR), not failed (409 ACCEPT_FAILED), within the last minute (409 ACCEPT_STALE). Without write_receipt, a repeat is 409 ACCEPT_ALREADY_ACCEPTED. With write_receipt=required, acceptance requests native-write evidence and a deadline only while unanswered; the same session's repeat answers 200 its existing acceptance without upgrading legacy metadata. Other write_receipt values are 400 MESSAGE_INPUT. Answers 200 the attempt and stored body, with answered=true for a stored reply, host failure or withdrawal. Acceptance leaves state and the send's claim alone and appends message.accepted. Recovery and positive native-write confirmation use the separate recover and written routes.",
	Handler:     (*server).acceptDelivery,
	Successor:   successorIs(http.MethodPut, "/messages/{id}/deliveries/{attempt}/state"),
	// Answering a delivery belongs to the session the attempt was sent to, not to any project.
	WriteClass: scopeSession,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: acceptedDelivery{}, Request: acceptDeliveryInput{}, Params: acceptDeliveryQuery{},
	},
})
