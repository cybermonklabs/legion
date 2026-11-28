package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/projects/{key}/access/groups/{name}",
	Auth:        authAny,
	Description: "As the project owner, add an existing group to the access list and return the list. A missing group is 404 GROUP_NOT_FOUND.",
	Handler:     (*server).writeProjectAccessGroup,
	WriteClass:  scopeProject,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
})
