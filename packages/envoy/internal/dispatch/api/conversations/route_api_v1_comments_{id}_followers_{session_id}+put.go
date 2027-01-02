package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}", Ended: routing.EndedV1,
	Caller:      routing.Caller{Kind: routing.CallerFollower},
	Sight:       routing.SightPath,
	Description: "Follow the comment thread a comment is in, so a person's later replies there reach the session: rejoin a thread it left, or hear one it never wrote in (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one that now acts for another person, and every Legion daemon's session, known or not, unless it proves that session, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone). A comment in an ask's thread answers 409 ASK_THREAD: follow the ask. " + apiasks.LimitedFollowerDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).followCommentThread(arg0, arg1)
	},
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
