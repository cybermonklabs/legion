package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/broadcasts",
	Caller:      callerRule{Kind: callerPerson},
	Sight:       sightUntilPrivate,
	Description: "Recent broadcasts, newest first, with their recipient and reply counts.",
	Handler:     (*server).listBroadcasts,
	Successor:   successorIs(http.MethodGet, "/broadcasts"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []broadcastSummary{}},
})
