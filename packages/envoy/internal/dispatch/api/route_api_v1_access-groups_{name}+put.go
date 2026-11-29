package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/access-groups/{name}",
	Auth:        authAny,
	Description: "Create an access group or replace its members as its owner. Set {owner} to transfer an existing group to another full member who has signed in. Limited members get 403 FULL_MEMBER_REQUIRED.",
	Handler:     (*server).writeAccessGroup,
	WriteClass:  scopeDeployment,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Request: accessGroupInput{}, Response: model.AccessGroup{}},
})
