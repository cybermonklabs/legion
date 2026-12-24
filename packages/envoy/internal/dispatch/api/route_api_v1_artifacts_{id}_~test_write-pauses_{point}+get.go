package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/_test/write-pauses/{point}", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: wait until a write of caller content parks at the armed pause.",
	Handler:     (*server).awaitWriteParked,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a write will reach rather than one the hook reads"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: writePauseState{}, Params: writePauseQuery{},
	},
})
