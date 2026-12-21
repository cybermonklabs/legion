package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/_test/schema-rechecks",
	Auth:        authAny,
	Description: "Test hook: count this process's schema-admission re-check passes and the document sockets they closed (each writable one the fleet no longer admits and each one whose word on creation changed), the ticks a test's hold skipped, and read the live window that paces them.",
	Handler:     (*server).getSchemaRechecks,
	TestHook:    true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: docs.SchemaRecheckCounts{}},
})
