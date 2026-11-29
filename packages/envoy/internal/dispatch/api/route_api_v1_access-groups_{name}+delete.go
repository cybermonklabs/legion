package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/access-groups/{name}",
	Auth:        authAny,
	Description: "Delete an access group as its owner and remove it from the project access lists that name it. Limited members get 403 FULL_MEMBER_REQUIRED.",
	Handler:     (*server).writeAccessGroup,
	WriteClass:  scopeDeployment,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusNoContent},
})
