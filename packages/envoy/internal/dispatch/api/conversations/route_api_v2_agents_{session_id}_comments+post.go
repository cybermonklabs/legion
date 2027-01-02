package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/comments", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightFilteredForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerListsSuspendedSessions},
		Description: "Post to one session's direct conversation, which needs the person scope: a comment the session " +
			"owns, whose direct_session_id names it, and, with reply_to, the person's next post in that conversation, " +
			"which keeps the thread's head in reply_to and the post it answers in answers. delivery is btw, aside or " +
			"steer (default steer), urgency low, med, high or blocking, and connected_only asks for a session running " +
			"now. It goes to that session alone: a mentions list that names anybody, also the session itself, is 400 " +
			"MENTION_INPUT and stores nothing, and a party the body names stays a plain reference. The person is recorded with the " +
			"credential's act, so a post an agent's token writes is a card and never the person's turn. Answers 201 " +
			"the post with its attempt as the relay settled it within a second, or pending. A limited member may write to their own agents and to " +
			"somebody else's that works in a project of theirs. A session that the caller sees suspended by the record of its actor's owner (GET /api/v2/agents) takes the write as one that the listener knows nothing about. While a project is private, and for a limited member at any time, a post to a " +
			"session that the caller may not write to, or that Dispatch does not know, answers its attempt pending and write_recipients with known false and no item, " +
			"whatever becomes of the attempt. A repeat under its " +
			"Idempotency-Key answers the post as it stands, and the person's own Send keeps its key, which only they " +
			"read back (send_request_key). " + core.ReplyQuoteDescription("reply_to_block", "INVALID_COMMENT"),
		Recovery: core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createDirectPost, Replay: (&Server{Server: s}).replayDirectPost}.On(s),
		Resource: "comments", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: directPostInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: displaymodel.ShapedComment{}},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, conversationkit.CommentInvalidRefusal, conversationkit.MentionInvalidRefusal, core.ValuePastBoundRefusal, conversationkit.BodyDecisionBlockRefusal,
			core.PostDeletedRefusal, core.TargetMissingRefusal, core.QuoteAmbiguousRefusal, core.SessionIDMalformedRefusal,
		},
	}
})
