package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Follow a comment thread. A session can follow itself; a credential with the person scope can add a session. To follow an ask's thread, follow the ask instead (409 ASK_THREAD).",
	Handler:     (*server).followCommentThread,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
