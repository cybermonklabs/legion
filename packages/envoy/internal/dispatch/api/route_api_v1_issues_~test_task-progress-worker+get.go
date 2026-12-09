package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/_test/task-progress-worker",
	Auth:        authAny,
	Description: "Test hook: what this process's task progress worker has done since it started: {boot_done, pause (running, pausing, paused), rounds, last_round: {number, cause (boot, wake, maintenance), drift_left} or null, maintenance, wakes}.",
	Handler:     (*server).readTaskProgressWorker,
	TestHook:    true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
