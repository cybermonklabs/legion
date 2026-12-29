package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/compaction-pauses/{point}",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: pause the next compaction after-fold, after it owns the document and folds its rows, before its write transaction.",
	Handler:     (*server).armCompactionPause,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
