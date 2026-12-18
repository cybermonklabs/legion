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
	Description: "Test hook: end the pause of this process's task progress worker, which goes back to its wait for its tick and runs no round on the resume's account, answering its state; 404 PAUSE_NOT_ARMED where no pause is asked or held." +
		"\n\n" +
		"The worker's next round is the one the next tick starts, and a pause it had not yet come to rest under is " +
		"withdrawn. The hook ends the pause of the process the call reached alone.",
	Handler:    (*server).resumeTaskProgressWorker,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
