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
	Description: "Test hook: what this process's task progress worker has done since it started: {boot_done, pause (running, pausing, paused), rounds, last_round: {number, cause (boot, maintenance), drift_left} or null, maintenance}." +
		"\n\n" +
		"boot_done is whether its boot round has ended, and pause is pausing while a pause is asked and its round has not " +
		"ended. rounds counts the rounds it has ended, and last_round is the last of them, with what started it and " +
		"whether it gave up with drift left. This build runs the boot round alone and no round after it, so rounds is " +
		"at most 1, cause is boot, and maintenance, the period of the maintenance tick an earlier build ran, is always " +
		"the empty string. The hook reads the process the call reached, not every process, and " +
		"answers 404 TEST_HOOKS_OFF where the document service carries no test hooks.",
	Handler:  (*server).readTaskProgressWorker,
	TestHook: true,
	// The test hooks' GET rows, which read this process's memory.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
