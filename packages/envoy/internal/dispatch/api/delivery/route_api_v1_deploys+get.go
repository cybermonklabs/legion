package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/deploys",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightOpenOnlyForAPI,
	Description: "Read each program's current deploy in ?repo=owner/repo, ordered by program, with its source, writer and known or unknown workflow run attempt, and the generation, image_digest and config_fingerprint its sender gave, each absent where it gave none." +
		"\n\n" +
		"dispatch deploys reads {repo, deploys}, with one current row per program in program order. Each row " +
		"gives the build, deploy time, source, writer and URL. Delivery rows also give the run ID and the " +
		"actual run attempt, or an unknown attempt.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listDeploys(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/deploys"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: deploysResponse{}, Params: deploysQuery{},
	},
})
