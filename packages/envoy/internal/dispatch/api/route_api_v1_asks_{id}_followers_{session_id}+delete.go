package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var routeDeleteV1AsksIdFollowersSessionId = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/asks/{id}/followers/{session_id}", ProjectOf: projectPathAsk, SessionPath: "session_id", SeenTarget: SeenAsk,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Unfollow an ask (a credential holding the person scope for any session; every other for its own session alone).",
	Handler:     (*server).unfollowAsk,
	Successor:   successorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
