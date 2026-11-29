package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/projects/{key}/access/tokens/{id}",
	Auth:        authAny,
	Description: "Revoke a live personal token that names this project. A visible project requires its owner, or the response is 403 PROJECT_OWNER_REQUIRED. A hidden or missing project is 404 PROJECT_NOT_FOUND. An id that names no live token listing this project is 404 NOT_FOUND.",
	Handler:     (*server).revokeProjectAgentToken,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a personal agent token id"},
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Shape:       routeShape{Status: http.StatusNoContent},
})
