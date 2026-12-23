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
			"issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it, of every project; any other service-account " +
			"token is 401 UNAUTHORIZED, a bearer Dispatch does not know, while that setting or " +
			"DISPATCH_PROJECT_REPOSITORY_READERS names any entry, and every other caller is answered as for a key no " +
			"project holds where it does not see the project, and 403 ACCESS_ACCOUNT_REQUIRED where it does. A key no " +
			"project holds is 404 PROJECT_NOT_FOUND.",
		Handler:  s.getProjectAccessAnswer,
		Read:     readNoHistory,
		Query:    projectAccessAnswerQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: model.AccessAnswer{}},
		Resource: "membership", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessAccountRefusal},
	}
})
