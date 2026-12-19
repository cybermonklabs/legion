package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Auth: authAny, Versions: onlyV2,
		Description: "Remove a repository from a project's spec sources. This can take the repository's issues out of " +
			"the person gate, so the route needs the person scope: a credential the deployment configured, the shared " +
			"token or a pod's, holds none and is 403 OAUTH_SCOPE_REQUIRED. Appends settings.spec_source.updated with " +
			"deleted true, which names the person as its writer. 204. A repository that is not owner/name is 400 " +
			"SOURCE_INPUT, one that is no source of the project 404 SOURCE_NOT_FOUND; 404 PROJECT_NOT_FOUND for a " +
			"project that does not exist.",
		Handler:  s.deleteSpecSourceV2,
		Resource: "spec-sources", Kind: kindItem, Key: "{owner}/{repo}",
		Shape: routeShape{Status: http.StatusNoContent},
		// A removal can take a repository's issues out of the person gate, so it is a person's call,
		// as it is on /api/v1.
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, sourceInputRefusal, specSourceMissingRefusal},
	}
})
