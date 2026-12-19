package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Auth:        authAny,
	Description: "Follow an ask (a credential holding the person scope for any session a message of the person's would reach; every other for its own session alone). A person's follow of a session that holds a Legion role of a project the person may not reach is 400 FOLLOWER_INPUT with the text such a message fails with (no live session and the id), and writes nothing; 503 ENVOY_UNAVAILABLE when the listener cannot answer.",
	Handler:     (*server).followAsk,
	Successor:   successorIs(http.MethodPut, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
