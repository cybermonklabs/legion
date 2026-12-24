package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/artifacts/{id}/_test/socket-pauses/{point}", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: release the document socket's token step parked at the pause and disarm it.",
	Handler:     (*server).releaseSocketPause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:       routeShape{Status: http.StatusOK, Response: socketPauseState{}},
})
