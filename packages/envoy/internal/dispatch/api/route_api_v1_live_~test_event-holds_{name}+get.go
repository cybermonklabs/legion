package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/live/_test/event-holds/{name}",
	Auth:        authAny,
	Description: "Test hook: {armed, parked} of the event hold {name} on this process, at once: whether it is armed, and whether a write parked at it.",
	Handler:     (*server).getEventHold,
	TestHook:    true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: eventHoldState{}},
})
