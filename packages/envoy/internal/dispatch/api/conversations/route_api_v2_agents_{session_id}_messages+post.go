package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/messages", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:      routing.SightFiltered,
		OwnerRules: []store.OwnerRule{store.OwnerListsSuspendedSessions},
		Description: "Send an issue-less targeted message to a session" +
			", which needs the person scope: delivery is btw, aside or steer, and a reply names a message " +
			"of this session's conversation in in_reply_to. Answers 201 the message with its attempt " +
			"as the relay settled it within a second, or pending. A session the Envoy listener knows and that is not running is a recipient: the listener " +
			"stores the message and hands it over when that session runs again, and the attempt is recorded queued; one " +
			"the listener knows nothing about is queued by Dispatch itself on that session's " +
			"own subject, the attempt " +
			"recorded queued too. A session that the caller sees suspended by the record of its actor's owner (GET /api/v2/agents) takes the write as one that the listener knows nothing about. Its attempt" +
			" fails with \"no live session <id>\" only where Dispatch cannot publish " +
			"that copy or the send asks for a session running now. A publish that gets no answer goes out again, while " +
			"the attempt may still be sent, before the attempt fails. connected_only asks for a " +
			"session running now and fails the attempt with \"the session is stopped\", nothing stored, as a person's own " +
			"Send or Aside whose whole body is one /model or /effort line always does. A limited member may write to their own agents and to " +
			"somebody else's that works in a project of theirs. While a project is private, and for a limited member at any time, a send to a " +
			"session that the caller may not write to, or that Dispatch does not know, answers its attempt pending and write_recipients with known false and no item, " +
			"whatever becomes of the attempt. A repeat under its Idempotency-Key " +
			"answers the message as it stands. 400 INVALID_MESSAGE or MESSAGE_INPUT for a " +
			"message it refuses, the second for an in_reply_to outside this session's conversation or in one the caller may not read among others. " +
			core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
		Recovery: core.RecoverableWrite[core.MessageRecovery]{Write: (&Server{Server: s}).createAgentMessageV2, Replay: (&Server{Server: s}).replayAgentMessage}.On(s),
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: CreateAgentMessageInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: core.ShapedMessage{}},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		Refusals: MessageWriteRefusals(),
	}
})
