package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/membership", Caller: callerRule{Kind: callerAccessAccount},
		Sight: sightPath, AccessAccountsReach: true,
		Description: "Read whether the person ?person= names may see the project, with the project's owner, visibility " +
			"and Slack channels and the person's member kind; with no person, visible is whether the project is public: " +
			"the membership answer the secrets broker reads. Only a verified service-account token whose subject and " +
			"issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it, including for a private project. " +
			"An unlisted verified service-account token gets 403 ACCESS_ACCOUNT_REQUIRED without a project lookup. " +
			"Other callers that cannot see the project get 404 PROJECT_NOT_FOUND, as for a key no project holds; " +
			"other callers that can see it get 403 ACCESS_ACCOUNT_REQUIRED. A listed token gets 404 PROJECT_NOT_FOUND for a key no project holds.",
		Handler:  s.getProjectAccessAnswer,
		Read:     readNoHistory,
		Query:    projectAccessAnswerQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: model.AccessAnswer{}},
		Resource: "membership", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessAccountRefusal},
	}
})
