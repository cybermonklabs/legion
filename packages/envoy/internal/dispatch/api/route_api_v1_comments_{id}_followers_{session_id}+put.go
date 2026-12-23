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
	Description: "Follow a comment thread. A session can follow itself; a credential with the person scope can add a session the person may reach. An inaccessible target answers 404 TARGET_NOT_FOUND. To follow an ask's thread, follow the ask instead (409 ASK_THREAD).",
	Handler:     (*server).followCommentThread,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
