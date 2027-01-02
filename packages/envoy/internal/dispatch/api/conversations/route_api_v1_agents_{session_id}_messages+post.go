package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1AgentsSessionIdMessages = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/agents/{session_id}/messages",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightFiltered,
	OwnerRules:  []store.OwnerRule{store.OwnerListsSuspendedSessions},
	Description: "Send an issue-less targeted message to a session: {body, delivery, in_reply_to?, in_reply_to_block?, quote?, occurrence?, connected_only?}, answered 201 with its attempt as the relay settled it within a second, or pending. A session the Envoy listener knows and that is not running is a recipient: the listener stores the message and hands it over when that session runs again, and the attempt is recorded queued rather than sent. A session the listener knows nothing about (\"no live session <id>\") is queued too: Dispatch publishes the message on that session's own subject itself, and publishes it again where it gets no answer, while the attempt may still be sent. A session that the caller sees suspended by the record of its actor's owner (GET /api/v2/agents) takes the write as one that the listener knows nothing about. The attempt fails with \"no live session <id>\" only where Dispatch cannot publish that copy or the send asks for a session running now. connected_only asks for a session that is running now and fails the attempt with \"the session is stopped\", nothing stored; every later attempt of the message asks what its first asked. A model or thinking switch the session would run as its own turn - a person's own Send or Aside, not one an agent wrote for them, whose whole body is one /model or /effort line, which would otherwise apply at an unknown later time - is held to a running session at every send whether or not the request set connected_only. Under an Idempotency-Key header (as every POST and PATCH takes one), a repeat with the same request answers 201 with the message the key made and its deliveries as they stand, Idempotency-Replayed: ?1. A limited member may write to their own agents and to somebody else's that works in a project of theirs. While a project is private, and for a limited member at any time, a send to a session that the caller may not write to, or that Dispatch does not know, answers its attempt pending and write_recipients with known false and no item, whatever becomes of the attempt, and an in_reply_to in a conversation the caller may not read is refused as one outside this session's conversation. A reply names the message it answers in in_reply_to, and one block of it in in_reply_to_block. " + core.ReplyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE"),
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.MessageRecovery]{Write: (&Server{Server: s}).createAgentMessage, Replay: (&Server{Server: s}).replayAgentMessage}.On(s)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/agents/{session_id}/messages"),
	WriteClass: routing.ScopeSession,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.ShapedMessage{}, Request: CreateAgentMessageInput{},
	},
})
