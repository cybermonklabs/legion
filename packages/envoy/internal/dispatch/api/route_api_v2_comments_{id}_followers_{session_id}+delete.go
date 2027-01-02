package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Stop an agent session following the thread of", Words: goingkit.GoingFollowWords, Example: "stop the reviewer agent from following the thread of this comment"},

		Method: http.MethodDelete, Pattern: "/comments/{id}/followers/{session_id}", Caller: routing.Caller{Kind: routing.CallerFollower}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Leave the comment thread a comment is in, so a person's later replies there no longer reach the " +
			"session, as a writer in the thread, of its document or of the issue's spec; a reply that mentions it still does, " +
			"the holder of the issue's claim or route still gets every reply, and a later comment of it in the thread rejoins " +
			"it. {id} is any comment of the thread, its first or a reply. A session's own credential leaves for itself, and a " +
			"credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one " +
			"that now acts for another person, and every Legion daemon's session, known or not (403 ACTOR_SESSION_MISMATCH); a bearer that holds no person " +
			"scope names its session in actor, and acting on another session is 403 FOLLOWER_FORBIDDEN. 204, also for a " +
			"session that never followed the thread, whose leave is recorded, and for one that has left it, which writes " +
			"nothing. 404 COMMENT_NOT_FOUND, once the follower rule admits the caller, for an id no comment has, or a comment " +
			"of a project the caller cannot read, unless its token is held to that project; 409 ASK_THREAD for a comment in " +
			"an ask's thread: unfollow the ask; 409 THREAD_ROOTLESS for a thread that reaches no first comment.",
		Handler:  (&server{Server: s}).unfollowCommentThreadV2,
		Resource: "followers", Kind: routing.KindItem, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, SessionPath: "session_id",
		IDs: conversations.V2CommentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversations.CommentMissingRefusal, conversations.CorrectionOfDirectRefusal, apiasks.FollowerSessionBlankRefusal, apiasks.FollowOfAnotherSessionRefusal,
			{Condition: apicode.CommentInAskThread, Code: apicode.AskThread},
			{Condition: apicode.ThreadWithoutRoot, Code: apicode.ThreadRootless},
		},
	}
})
