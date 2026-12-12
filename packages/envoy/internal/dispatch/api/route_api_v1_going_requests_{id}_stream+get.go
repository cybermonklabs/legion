package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/going/requests/{id}/stream",
	Auth:        authAny,
	Description: goingStreamDescription(),
	Handler:     (*server).streamGoingAnswer,
	Successor:   successorIs(http.MethodGet, "/going-requests/{id}/stream"),
	ID:          &idRoute{Reason: "a going request's run id, which the route reads for its own author alone and answers for itself"},
	Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "The read ends a run that has no terminal frame after ends_at plus the five-second stream grace. It records a SERVER_RESTARTED error frame and its interaction value on the request's context (endGoingRun). A concurrent terminal write keeps its own ending."},
	Shape: routeShape{
		Status:             http.StatusOK,
		Opaque:             "the run's answer is a text/event-stream of hand-written id:/event:/data: frames, not one JSON body",
		OpaqueContentTypes: []string{"text/event-stream"},
	},
})
