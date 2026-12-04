package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/access", Auth: authAny,
		Read:        readNoHistory,
		Description: "Read the project's owner, visibility, and access list. A hidden or missing project is 404 PROJECT_NOT_FOUND.",
		Handler:     s.getProjectAccess,
		Resource:    "access", Kind: kindSingleton,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		OAuthScopes: v2PersonScope,
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
