package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: at before-room-persistence, park the document's browser updates until release. At after-first-append or after-commit, park the document's next live write.",
	Handler:     (*server).armLiveWritePause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
