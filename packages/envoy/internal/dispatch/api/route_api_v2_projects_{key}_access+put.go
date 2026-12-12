package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Auth: authAny, Versions: onlyV2,
		Description: "Change a visible project's access as its owner. Set owner to a full member who has signed in, or set visibility to public. Until the private-project switch ships, private is 409 PRIVATE_PROJECTS_OFF.",
		Handler:     s.putProjectAccessV2,
		Resource:    "access", Kind: kindSingleton,
		Scope: scopeProject, ProjectOf: projectPathProject, OAuthScopes: v2SettlesScope,
		Body:  requestBody{Kind: bodyJSON, Type: projectAccessInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed},
			apicode.Refusal{Condition: apicode.PrivateVisibilityOff, Code: apicode.PrivateProjectsOff}),
	}
})
