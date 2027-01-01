package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/credential-requests/machine-lookup",
	Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:       routing.SightOpenOnly,
	Description: "Resolve a pending machine login by its typed confirmation code, returning its facts.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).lookupMachineCredential(arg0, arg1)
	},
	GoingExempt:       core.GoingWriteNoToolYet,
	Successor:         core.SuccessorIs(http.MethodPost, "/machine-login-lookups"),
	WriteClass:        routing.ScopeDeployment,
	ApproveOnly:       true,
	CreatesCredential: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: cipherwire.RecordResponse{}, Request: cipherwire.MachineLookupRequest{},
	},
})
