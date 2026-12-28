//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/issues/_test/task-progress-worker/pause",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: pause this process's task progress worker, answering its state once it holds at rest, after the round it ran has ended, with no transaction and no owner lock open; 409 PAUSE_ARMED where a pause is asked or held already." +
		"\n\n" +
		"The round the worker ran as the pause was asked may be its boot round. A held worker runs no round, whatever " +
		"wakes it, until the pause ends. The call waits for the worker as long as the request lasts, and a request " +
		"that ends first withdraws the pause. 404 PAUSE_NOT_ARMED where a resume withdrew this pause before the worker " +
		"came to rest under it. The hook pauses the worker of the process the call reached alone.",
	Handler:    (*server).pauseTaskProgressWorker,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
