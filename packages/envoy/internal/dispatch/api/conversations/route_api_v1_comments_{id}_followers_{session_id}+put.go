package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePutV1CommentsIdFollowersSessionId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Caller:      routing.Caller{Kind: routing.CallerFollower},
	Sight:       routing.SightPath,
	Description: "Follow the comment thread a comment is in, so a person's later replies there reach the session: rejoin a thread it left, or hear one it never wrote in (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone). A comment in an ask's thread answers 409 ASK_THREAD: follow the ask.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).followCommentThread(arg0, arg1)
	},
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
