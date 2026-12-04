package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/access", Caller: callerRule{Kind: callerPersonApprove}, Versions: onlyV2,
		OwnerRules:  []store.OwnerRule{store.OwnerPrivateBucket, store.OwnerReachedProjects, store.OwnerSessionProject},
		Description: "Change a visible project's access as its owner. Set owner to a full member who has signed in, or set visibility to public. Until the private-project switch ships, private is 409 PRIVATE_PROJECTS_OFF.",
		Handler:     s.putProjectAccessV2,
		Resource:    "access", Kind: kindSingleton,
		Scope: scopeProject, ProjectOf: projectPathProject,
		Body:  requestBody{Kind: bodyJSON, Type: projectAccessInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Refusals: projectAccessWriteRefusals(accessInputRefusal, bucketUnavailableRefusal, bucketValueTooLargeRefusal,
			apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed},
			apicode.Refusal{Condition: apicode.PrivateVisibilityOff, Code: apicode.PrivateProjectsOff}),
	}
})
