package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/members/{email}",
	Auth:        authAny,
	Description: "Set a member's kind to full or limited as an administrator. Register the email if the person has not signed in. Refuse 409 MEMBER_OWNS if making the person limited would leave them owning a project or an access group.",
	Handler:     (*server).putMember,
	WriteClass:  scopeDeployment,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Request: memberInput{}, Response: model.Member{}},
})
