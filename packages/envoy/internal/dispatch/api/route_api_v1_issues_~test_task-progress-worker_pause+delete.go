//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/issues/_test/task-progress-worker/pause",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: end the pause of this process's task progress worker, which goes back to its wait and runs no round on the resume's account, answering its state as the resume left it; 404 PAUSE_NOT_ARMED where no pause is asked or held." +
		"\n\n" +
		"The worker's next round is the one the next wake or due time starts, a wake that came while it was held among " +
		"them, and a pause it had not yet come to rest under is withdrawn. The hook ends the pause of the process the " +
		"call reached alone.",
	Handler:    (*server).resumeTaskProgressWorker,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
