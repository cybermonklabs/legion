package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/signins/{id}/revoke",
	Caller:      core.CallerRule{Kind: core.CallerPersonApproveForAPI},
	Sight:       core.SightOwnForAPI,
	Description: "End one of the caller's own sign-ins: that machine trades no token for them again and every access token already minted under it ends, while their sign-ins on other machines keep working. A sign-in of anyone else is an unknown id.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).revokeSignIn(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodDelete, "/me/signins/{id}"),
	WriteClass:  core.ScopeDeploymentForAPI,
	ID:          &core.IdRoute{Reason: "a sign-in id at the secrets broker"},
	ApproveOnly: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: wire.PersonSignInRevokedResponse{},
	},
})
