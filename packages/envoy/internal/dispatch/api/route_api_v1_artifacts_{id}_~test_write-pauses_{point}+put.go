package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/artifacts/{id}/_test/write-pauses/{point}", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: park the document's next write of caller content on this process at a point (after-read: its request read, before its transaction takes a lock).",
	Handler:     (*server).armWritePause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a write will reach rather than one the hook reads"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
