package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var routePutV1AsksIdFollowersSessionId = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      callerRule{Kind: callerFollower},
	Sight:       sightPath,
	Description: "Follow an ask (a credential holding the person scope for any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last for another person, 403 ACTOR_SESSION_MISMATCH; every other for its own session alone).",
	Handler:     askRoute((*askroutes.Routes).Follow),
	Successor:   successorIs(http.MethodPut, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
