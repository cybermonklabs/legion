//go:build testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/_test/task-progress-worker",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: what this process's task progress worker has done since it started: {boot_done, pause (running, pausing, paused), rounds, last_round: {number, cause (boot, owed), drift_left} or null}." +
		"\n\n" +
		"boot_done is whether its boot round has ended, and pause is pausing while a pause is asked and its round has not " +
		"ended. rounds counts the rounds it has ended, and last_round is the last of them, with what started it (boot, or " +
		"owed: a wake or a due time) and whether it left an owed issue it could not lock or record. The hook reads the " +
		"process the call reached, not every process, and answers 404 TEST_HOOKS_OFF where the document service carries " +
		"no test hooks.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).readTaskProgressWorker(arg0, arg1)
	},
	TestHook: true,
	Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
