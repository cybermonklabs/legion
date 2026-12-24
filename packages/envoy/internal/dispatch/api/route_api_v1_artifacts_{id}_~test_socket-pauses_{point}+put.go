package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/{id}/_test/socket-pauses/{point}", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: park the token step of the document's next socket on this process at a point (before-token, after-token-read).",
	Handler:     (*server).armSocketPause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
