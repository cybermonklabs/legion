package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routeDeleteV1AsksIdFollowersSessionId = declareRoute(routeDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      callerRule{Kind: callerFollower},
	Sight:       sightPath,
	Description: "Unfollow an ask (a credential holding the person scope for any session; every other for its own session alone). " + askFollowerRemoveScope,
	Handler:     (*server).unfollowAsk,
	Successor:   successorIs(http.MethodDelete, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
