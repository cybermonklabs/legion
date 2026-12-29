package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/compaction-pauses/{point}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: wait until the document's compaction reaches the armed pause.",
	Handler:     (*server).awaitCompactionParked,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: writePauseState{}, Params: writePauseQuery{}},
})
