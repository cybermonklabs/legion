package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/signins/{id}/revoke",
	Caller:      callerRule{Kind: callerPersonApprove},
	Sight:       sightOwn,
	Description: "End one of the caller's own sign-ins: that machine trades no token for them again and every access token already minted under it ends, while their sign-ins on other machines keep working. A sign-in of anyone else is an unknown id.",
	Handler:     (*server).revokeSignIn,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodDelete, "/me/signins/{id}"),
	WriteClass:  scopeDeployment,
	ID:          &idRoute{Reason: "a sign-in id at the secrets broker"},
	ApproveOnly: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: wire.PersonSignInRevokedResponse{},
	},
})
