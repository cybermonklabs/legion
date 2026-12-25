package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:            http.MethodPost,
	Pattern:           "/api/v1/credential-requests/machine-lookup",
	Auth:              authAny,
	Sight:             sightOpenOnly,
	Description:       "Resolve a pending machine login by its typed confirmation code, returning its facts.",
	Handler:           (*server).lookupMachineCredential,
	GoingExempt:       goingWriteNoToolYet,
	Successor:         successorIs(http.MethodPost, "/machine-login-lookups"),
	WriteClass:        scopeDeployment,
	OAuthScopes:       routeScopeSet{model.ScopePerson, model.ScopeApprove},
	ApproveOnly:       true,
	CreatesCredential: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: wire.RecordResponse{}, Request: wire.MachineLookupRequest{},
	},
})
