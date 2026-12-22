package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/reindex-owed",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: re-index, with no event, the oldest comment, ask or issue message a queue owes an index of its text (refs.ReindexOwed), once; 204 once it is indexed, 404 NOT_FOUND when no queue owes one.",
	Handler:     (*server).reindexOwedText,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent},
})
