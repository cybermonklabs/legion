package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/access", Auth: authAny,
		Sight: sightPath, AdminsReach: true,
		Description: "Read who may see the project and who changes that: its owner, its visibility (public or private), " +
			"the people and groups its list names, the people it names who have not signed in, and its Slack channels. " +
			"A project the caller does not see is 404 PROJECT_NOT_FOUND, as a key no project holds; an administrator " +
			"(DISPATCH_ADMINS) reads every project's, and still reads none of a private project's issues, documents or " +
			"sessions unless its list names them.",
		Handler:     s.getProjectAccess,
		Read:        readNoHistory,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		OAuthScopes: v2PersonScope,
		Resource:    "access", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})
