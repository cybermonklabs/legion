package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/artifacts/{id}/_test/write-pauses/{point}", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       SightPath,
	Description: "Test hook: release the write of caller content parked at the pause and disarm it.",
	Handler:     (*server).releaseWritePause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a write will reach rather than one the hook reads"},
	Shape:       routeShape{Status: http.StatusOK, Response: writePauseState{}},
})
