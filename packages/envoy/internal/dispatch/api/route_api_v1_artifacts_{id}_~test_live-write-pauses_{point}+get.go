package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: wait until a live write, or the compaction sweep's pass, parks at the armed pause.",
	Handler:     (*server).awaitLiveWriteParked,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: liveWritePauseState{}, Params: liveWritePauseQuery{},
	},
})
