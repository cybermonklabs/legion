package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/messages/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.AnswersAtACut(s.DeclaredRead("GET /api/v1/messages/{id}"), asOfMessageV2AtACut),
		Description: "Read the conversation a message belongs to, by the id of any message in it, issue-less or not: " +
			"the thread root's own fields at top level with its delivery attempts, and replies, the messages replying to " +
			"it, oldest first, each with its own attempts. include=blocks adds blocks, the current blocks of the message " +
			"the id names, in body order, from and " +
			"to UTF-16 code units into its stored body, ref absent for a direct message's block; a message owed a block " +
			"index answers indexed false and no blocks. An issue thread is read by any caller. A direct (issue-less) " +
			"thread is read by a credential holding the person scope, since the conversation is that person's own, less each " +
			"message by an agent that the caller may not see; a message to such an agent shows its first attempt as it was " +
			"stored, whatever became of it. Every other credential reads as the session it proves, or as the one named in session= where it proves none (400 " +
			"SESSION_REQUIRED where it names none), and reads only one whose root targets that session or " +
			"that it replied in, or whose target the listener confirms that it replaced (403 THREAD_FORBIDDEN), a guard against reading another session's " +
			"conversation by mistake. A read that a replacement alone permits carries replaced_session, the session that the root targets. A credential that names a person, a personal token, is refused a session that now acts for another person, and every Legion daemon's session, known or not (403 ACTOR_SESSION_MISMATCH); the deployment's shared " +
			"token and a service-account token name no person and are not judged so. An id written short - 8 characters or more of the " +
			"hex digits and hyphens an id starts with - names the one message that carries it (409 ID_AMBIGUOUS where two " +
			"or more do). 404 MESSAGE_NOT_FOUND for an id no message has.",
		Handler:  (&Server{Server: s}).getMessageV2,
		Resource: "messages", Kind: routing.KindItem, Key: "{id}",
		Query:        messageReadV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: messageReadV2{}},
		IDs:          v2MessageIDs(),
		AbsentFields: slices.Concat(messageFieldsV2(""), messageFieldsV2("/replies/*")),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, conversationkit.MessageMissingRefusal, directThreadNoSessionRefusal, directThreadOutsideRefusal,
			core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal, core.FormNotServedAtACutRefusal,
		},
	}
})
