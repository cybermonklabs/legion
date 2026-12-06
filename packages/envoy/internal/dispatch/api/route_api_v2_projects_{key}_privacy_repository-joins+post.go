package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/privacy/repository-joins", Auth: authAny, Versions: onlyV2,
		Description: "Request admission of one canonical repository to a visible closing or private project. GitHub must verify its name and positive id before any transaction. A new request is 201; a repeated request for the same name and id is 200 with its current open join. A pending join admits nothing. Readiness requires every currently repository-scoped stopper, and a ready matching join is consumed only by the production membership write. The project, repository and requested_at identify the join; no separate join id exists.",
		Handler:     s.postRepositoryJoin, Body: requestBody{Kind: bodyJSON, Type: repositoryJoinInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: access.RepositoryJoin{}, Also: []routeAnswer{{Status: http.StatusOK, Body: access.RepositoryJoin{}}}},
		Scope: scopeProject, ProjectOf: projectPathProject, Resource: "repository-join", Kind: kindItem,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, databaseUnavailableRefusal,
			{Condition: apicode.RepositoryJoinInvalid, Code: apicode.RepositoryJoinInput},
			{Condition: apicode.ProjectIsPublic, Code: apicode.ProjectPublic},
			{Condition: apicode.RepositoryAdmissionExists, Code: apicode.RepositoryAlreadyAdmitted},
			{Condition: apicode.RepositoryIdentityMissing, Code: apicode.RepositoryIDUnavailable},
			{Condition: apicode.RepositoryIdentityUnverified, Code: apicode.RepositoryIDUnverified}},
	}
})
