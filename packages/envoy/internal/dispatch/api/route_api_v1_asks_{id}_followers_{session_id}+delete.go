package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Auth:        authAny,
	Description: "Unfollow an ask (a credential holding the person scope for any session a message of the person's would reach; every other for its own session alone). A person's unfollow of a session that holds a Legion role of a project the person may not reach answers 404 FOLLOWER_NOT_FOUND, as for a session that does not follow, and changes nothing; 503 ENVOY_UNAVAILABLE when the listener cannot answer.",
	Handler:     (*server).unfollowAsk,
	Successor:   successorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
