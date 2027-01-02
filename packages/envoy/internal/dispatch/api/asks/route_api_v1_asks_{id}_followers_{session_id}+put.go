package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}", Ended: routing.EndedV1,
	Caller:      routing.Caller{Kind: routing.CallerFollower},
	Sight:       routing.SightPath,
	Description: "Follow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one that now acts for another person, and every Legion daemon's session, known or not, unless it proves that session, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone). " + LimitedFollowerDescription,
	Handler:     askRoute((*askroutes.Routes).Follow),
	Successor:   core.SuccessorIs(http.MethodPut, "/asks/{id}/followers/{session_id}"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
