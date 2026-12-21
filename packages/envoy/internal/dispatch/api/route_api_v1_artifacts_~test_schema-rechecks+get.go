package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/_test/schema-rechecks",
	Caller:  callerRule{Kind: callerSignedIn},
	// This process's own re-check counts, no project's row, as its sibling hooks quiesce and rooms.
	Sight:       sightDeployment,
	Description: "Test hook: count this process's schema-admission re-check passes and the writable document sockets they closed, and read the live window that paces them.",
	Handler:     (*server).getSchemaRechecks,
	TestHook:    true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: docs.SchemaRecheckCounts{}},
})
