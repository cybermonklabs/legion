package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/messages/{id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/messages/{id}"),
		Description: "Read the conversation a message belongs to, by the id of any message in it, issue-less or not: " +
			"the thread root's own fields at top level with its delivery attempts, and replies, the messages replying to " +
			"it, oldest first, each with its own attempts. include=blocks adds blocks, the current blocks of the message " +
			"the id names, in body order, from and " +
			"to UTF-16 code units into its stored body, ref absent for a direct message's block; a message owed a block " +
			"index answers indexed false and no blocks. An issue thread is read by any caller. A direct (issue-less) " +
			"thread is read whole by a credential holding the person scope, since the conversation is that person's own; " +
			"every other credential names its session in session= and reads only one whose root targets that session, " +
			"that it replied in, or whose recipient the Envoy listener says it replaced (400 SESSION_REQUIRED, 403 " +
			"THREAD_FORBIDDEN, and 503 ENVOY_UNAVAILABLE when the listener cannot say who replaced the recipient). " +
			"A credential that names a person, including a personal token, gets 403 ACTOR_SESSION_MISMATCH for a session " +
			"a secrets-broker token proved last for another person. The shared token and a service-account token name no " +
			"person. An id written short - 8 characters or more of the hex digits and hyphens an id starts with - " +
			"names the one readable message that carries it (409 ID_AMBIGUOUS where two or more do). " +
			"404 MESSAGE_NOT_FOUND for a short id no readable message carries or a whole id no message has.",
		Handler:  (&server{Server: s}).getMessageV2,
		Resource: "messages", Kind: core.KindItemForAPI, Key: "{id}",
		Query: messageReadV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: messageReadV2{}},
		IDs:   v2MessageIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.MessageMissingRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal,
			core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal,
		},
	}
})
