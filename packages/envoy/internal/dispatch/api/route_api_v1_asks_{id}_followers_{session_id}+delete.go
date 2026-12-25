package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Unfollow an ask. A session credential without the person scope can unfollow only for itself. An unknown or unreachable session answers as a session that does not follow.",
	Handler:     (*server).unfollowAsk,
	Successor:   successorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
