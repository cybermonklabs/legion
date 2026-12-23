package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/_test/task-progress-worker",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: what this process's task progress worker has done since it started: {boot_done, pause (running, pausing, paused), rounds, last_round: {number, cause (boot, owed), drift_left} or null}." +
		"\n\n" +
		"boot_done is whether its boot round has ended, and pause is pausing while a pause is asked and its round has not " +
		"ended. rounds counts the rounds it has ended, and last_round is the last of them, with what started it (boot, or " +
		"owed: a wake or a due time) and whether it left an owed issue it could not lock or record. The hook reads the " +
		"process the call reached, not every process, and answers 404 TEST_HOOKS_OFF where the document service carries " +
		"no test hooks.",
	Handler:  (*server).readTaskProgressWorker,
	TestHook: true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
