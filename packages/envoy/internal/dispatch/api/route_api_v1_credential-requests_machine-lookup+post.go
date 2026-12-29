package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

var _ = declareRoute(routeDecl{
	Method:            http.MethodPost,
	Pattern:           "/api/v1/credential-requests/machine-lookup",
	Caller:            callerRule{Kind: callerPersonApprove},
	Sight:             sightOpenOnly,
	Description:       "Resolve a pending machine login by its typed confirmation code, returning its facts.",
	Handler:           (*server).lookupMachineCredential,
	GoingExempt:       goingWriteNoToolYet,
	Successor:         successorIs(http.MethodPost, "/machine-login-lookups"),
	WriteClass:        scopeDeployment,
	ApproveOnly:       true,
	CreatesCredential: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: wire.RecordResponse{}, Request: wire.MachineLookupRequest{},
	},
})
