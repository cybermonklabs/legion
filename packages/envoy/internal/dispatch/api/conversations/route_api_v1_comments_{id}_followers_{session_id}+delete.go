package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

<<<<<<< refs/x/p316f:packages/envoy/internal/dispatch/api/conversations/route_api_v1_comments_{id}_followers_{session_id}+delete.go
var RouteDeleteV1CommentsIdFollowersSessionId = core.DeclareRoute(core.RouteDecl{
=======
var _ = core.DeclareRoute(core.RouteDecl{
>>>>>>> refs/x/c2real10:packages/envoy/internal/dispatch/api/route_api_v1_comments_{id}_followers_{session_id}+delete.go
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Caller:      core.CallerRule{Kind: core.CallerFollowerForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Leave the comment thread a comment is in, so a person's later replies there no longer reach the session, as a writer in the thread, of its document or of the issue's spec; a reply that mentions it still does, the holder of the issue's claim or route still gets every reply, and a later comment of it in the thread rejoins it (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone). A comment in an ask's thread answers 409 ASK_THREAD: unfollow the ask.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).unfollowCommentThread(arg0, arg1)
	},
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
