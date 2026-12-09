package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/_test/task-progress-worker/pause",
	Auth:        authAny,
	Description: "Test hook: end the pause of this process's task progress worker, which goes back to its wait for a wake or a tick and runs no round on the resume's account, answering its state; 404 PAUSE_NOT_ARMED where no pause is asked or held.",
	Handler:     (*server).resumeTaskProgressWorker,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
