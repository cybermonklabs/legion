//go:build testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodDelete,
	Pattern: "/api/v1/issues/_test/task-progress-worker/pause",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightDeploymentForAPI,
	Description: "Test hook: end the pause of this process's task progress worker, which goes back to its wait and runs no round on the resume's account, answering its state as the resume left it; 404 PAUSE_NOT_ARMED where no pause is asked or held." +
		"\n\n" +
		"The worker's next round is the one the next wake or due time starts, a wake that came while it was held among " +
		"them, and a pause it had not yet come to rest under is withdrawn. The hook ends the pause of the process the " +
		"call reached alone.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).resumeTaskProgressWorker(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: docs.TaskProgressWorkerState{}},
})
