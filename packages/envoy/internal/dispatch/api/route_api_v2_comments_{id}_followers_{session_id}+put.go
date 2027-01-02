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
		Going: goingapi.Declared{Row: "Make an agent session follow the thread of", Words: goingkit.GoingFollowWords, Example: "have the reviewer agent follow the thread of this comment"},

		Method: http.MethodPut, Pattern: "/comments/{id}/followers/{session_id}", Caller: routing.Caller{Kind: routing.CallerFollower}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Follow the comment thread a comment is in, so a person's later replies there reach the session: rejoin " +
			"a thread it left, or hear one it never wrote in. {id} is any comment of the thread, its first or a reply. A " +
			"session's own credential follows for itself, and a credential holding the person scope for any session, though a " +
			"token, unlike a browser's sign-in, is refused one that now acts for another person, and every Legion daemon's session, known or not (403 " +
			"ACTOR_SESSION_MISMATCH); a bearer that holds no person scope names its session in actor, and acting on another " +
			"session is 403 FOLLOWER_FORBIDDEN. Answers 200 the follower as GET /api/v2/comments/{id}/followers lists it: a " +
			"session that wrote in the thread and has not left it since follows it already, and its how stays writer. A session " +
			"that the caller may not see, which that list leaves out, is answered with an empty title. Following " +
			"a thread the session already follows answers the same and writes nothing. 404 COMMENT_NOT_FOUND, once the " +
			"follower rule admits the caller, for an id no comment has, or a comment of a project the caller cannot read, " +
			"unless its token is held to that project; 409 ASK_THREAD for a comment in an ask's thread: follow the ask; 409 " +
			"THREAD_ROOTLESS for a thread that reaches no first comment. " + apiasks.LimitedFollowerDescription,
		Handler:                (&server{Server: s}).followCommentThreadV2,
		AuthorizeStoredSuccess: (&server{Server: s}).rereadFollowerTitle,
		Resource:               "followers", Kind: routing.KindItem, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: conversations.CommentThreadFollower{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, SessionPath: "session_id",
		IDs: conversations.V2CommentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversations.CommentMissingRefusal, conversations.CorrectionOfDirectRefusal, apiasks.FollowerSessionBlankRefusal, apiasks.FollowerSessionTokenRefusal, apiasks.FollowerSessionLongRefusal, apiasks.FollowerUnreachedRefusal, apiasks.FollowOfAnotherSessionRefusal,
			{Condition: apicode.CommentInAskThread, Code: apicode.AskThread},
			{Condition: apicode.ThreadWithoutRoot, Code: apicode.ThreadRootless},
		},
	}
})
