package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var routeDeleteV1AsksIdFollowersSessionId = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      callerRule{Kind: callerFollower},
	Sight:       sightPath,
	Description: "Unfollow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone).",
	Handler:     (*server).unfollowAsk,
	Successor:   successorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
