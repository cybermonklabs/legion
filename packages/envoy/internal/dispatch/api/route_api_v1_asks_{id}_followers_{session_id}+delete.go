package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var routeDeleteV1AsksIdFollowersSessionId = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      routing.Caller{Kind: routing.CallerFollower},
	Sight:       routing.SightPath,
	Description: "Unfollow an ask (a credential holding the person scope for any session; every other for its own session alone).",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).unfollowAsk(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: core.ActorInput{}, OptionalRequest: true},
})
