package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/_test/compaction-pauses/{point}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: release the document's paused compaction and disarm its pause.",
	Handler:     (*server).releaseCompactionPause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Shape:       routeShape{Status: http.StatusOK, Response: writePauseState{}},
})
