package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/durable-tree",
	Auth:        authAny,
	Description: "Test hook: read a document as its stored snapshot and updates rebuild it in a fresh document, never a resident room's tree, with the browsers this process has connected to it and whether a room of it is resident here, both read together after the rebuild: {tree, connections, resident, source: \"stored updates\"}.",
	Handler:     (*server).getDurableTree,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, which the hook loads as the text route loads it"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: durableTreeAnswer{}},
})
