package asks

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	askroutes "github.com/cybermonklabs/legion/dispatch/internal/asks/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      routing.Caller{Kind: routing.CallerFollower},
	Sight:       routing.SightPath,
	Description: "Unfollow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one that now acts for another person, and every Legion daemon's session, known or not, unless it proves that session, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone).",
	Handler:     askRoute((*askroutes.Routes).Unfollow),
	Successor:   core.SuccessorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
