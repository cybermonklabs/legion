package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const codegraphRegistrationPath = "/api/v1/codegraph-engine/registration"

var _ = core.DeclareRoute(core.RouteDecl{
	Method: http.MethodGet, Pattern: codegraphRegistrationPath,
	Caller: core.CallerRule{Kind: core.CallerAdminForAPI, Admins: core.AdminCodegraphRegistration}, Sight: core.SightDeploymentForAPI,
	Read:        core.ReadNoHistory,
	Description: "Read the live registration of one CodeGraph engine: its bucket pair, release, state and recorded engine settings, as NAME=VALUE sorted by name. Supply its lowercase SHA-256 hash and test=true or test=false. The release gate's verified Google identity or an administrator of the owner project may read it.",
	Handler: func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		(&server{Server: s}).readCodegraphRegistration(w, r)
	},
	Shape: core.RouteShape{Status: http.StatusOK, Response: codegraphRegistrationResponse{}, Params: codegraphRegistrationQuery{}},
})
