package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/access/groups/{name}",
	Auth:        authAny,
	Description: "As the project owner, remove a group from the access list and return the list.",
	Handler:     (*server).writeProjectAccessGroup,
	WriteClass:  scopeProject,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
})
