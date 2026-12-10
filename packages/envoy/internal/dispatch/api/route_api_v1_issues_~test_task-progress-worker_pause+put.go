package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/issues/_test/task-progress-worker/pause",
	Auth:        authAny,
	Description: "Test hook: pause this process's task progress worker, answering its state once it holds at rest, after the round it ran has ended, with no transaction and no owner lock open; 409 PAUSE_ARMED where a pause is asked or held already.",
	Handler:     (*server).pauseTaskProgressWorker,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
