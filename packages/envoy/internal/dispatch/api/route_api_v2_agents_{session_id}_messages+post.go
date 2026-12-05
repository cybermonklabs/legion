package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/messages", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerDeliverySession, store.OwnerNamedSessionNode, store.OwnerReferenceRows, store.OwnerSessionProject, store.OwnerSessionSight},
		Description: "Send an issue-less targeted message to a session" +
			", which needs the person scope: delivery is btw, aside or steer, and a reply names a message " +
			"of this session's conversation in in_reply_to. It is answered 201 once its own " +
			"attempt has settled. A session the Envoy listener knows and that is not running is a recipient: the listener " +
			"stores the message and hands it over when that session runs again, and the attempt is recorded queued; one " +
			"the listener knows nothing about is queued by Dispatch itself on that session's " +
			"own subject, the attempt " +
			"recorded queued too, and its attempt fails with \"no live session <id>\" only where Dispatch cannot publish " +
			"that copy or the send asks for a session running now. connected_only asks for a " +
			"session running now and fails the attempt with \"the session is stopped\", nothing stored, as a person's own " +
			"Send or Aside whose whole body is one /model or /effort line always does. A repeat under its Idempotency-Key " +
			"answers the message as it stands, its owed attempt sent first. 400 INVALID_MESSAGE or MESSAGE_INPUT for a " +
			"message it refuses, the second for an in_reply_to outside this session's conversation among others. " +
			replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Handler:  s.createAgentMessageV2,
		Resource: "messages", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: createAgentMessageInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: shapedMessage{}},
		Scope: scopeSession, SessionPath: "session_id",
		Replay:   replayRecovered(s, s.replayAgentMessage),
		Refusals: messageWriteRefusals(),
	}
})
