package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/membership", Auth: authBearer,
		Sight: sightPath, AccessAccountsReach: true,
		Description: "Read whether the person ?person= names may see the project, with the project's owner, visibility " +
			"and Slack channels and the person's member kind; with no person, visible is whether the project is public: " +
			"the membership answer the secrets broker reads. Only a verified service-account token whose subject and " +
			"issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it, of every project. When any service-account " +
			"list is set, a service token not listed for this route is 401 UNAUTHORIZED. Other callers receive " +
			"the same 404 PROJECT_NOT_FOUND as for an unknown project if they cannot see it, or 403 ACCESS_ACCOUNT_REQUIRED if they can. " +
			visibilityNotReadyNote,
		Handler:  s.getProjectAccessAnswer,
		Read:     readNoHistoryNoted(visibilityRevisionNote),
		Query:    projectAccessAnswerQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: model.AccessAnswer{}},
		Resource: "membership", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessAccountRefusal, visibilityNotReadyRefusal},
	}
})
