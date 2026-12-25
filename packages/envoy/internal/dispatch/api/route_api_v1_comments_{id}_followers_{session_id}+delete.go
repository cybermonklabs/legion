package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/comments/{id}/followers/{session_id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Leave a comment thread. A session credential without the person scope can unfollow only for itself. An unknown or unreachable session is unchanged. Leaving does not stop replies that reach the session by a mention, claim, or issue route. To leave an ask's thread, unfollow the ask instead (409 ASK_THREAD).",
	Handler:     (*server).unfollowCommentThread,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
