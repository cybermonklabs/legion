package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/repositories/{owner}/{name}/project", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Description: "Set a repository's one owner project, or clear its owner with project null, as an administrator " +
			"signed in as themselves. A repository owned by a private project cannot be cleared or transferred " +
			"(409 REPOSITORY_OWNER_PRIVATE). Repository names are stored in lowercase without a trailing .git. " +
			"The new owner is copied to every repository-keyed row in committed batches before this call answers. " +
			"A caller who is not an administrator is 403 ADMIN_REQUIRED, a missing project is 404 PROJECT_NOT_FOUND, " +
			"and a project member that is missing or neither a project key nor null is 400 INVALID_PROJECT.",
		Handler: s.putRepositoryOwner,
		Body:    requestBody{Kind: bodyJSON, Type: repositoryOwnerInput{}},
		Shape:   routeShape{Status: http.StatusOK, Response: repositoryOwnerResponse{}},
		Scope:   scopeDeployment, OAuthScopes: v2SettlesScope,
		Resource: "project", Kind: kindSingleton,
		NoCommand: "Operator administration uses envoy-dispatch repository-owner.",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, adminRequiredRefusal, repositoryPathInvalidRefusal, projectMissingRefusal,
			{Condition: apicode.RepositoryOwnershipInputInvalid, Code: apicode.InvalidProject},
			{Condition: apicode.RepositoryOwnerStillPrivate, Code: apicode.RepositoryOwnerPrivate},
		},
	}
})
