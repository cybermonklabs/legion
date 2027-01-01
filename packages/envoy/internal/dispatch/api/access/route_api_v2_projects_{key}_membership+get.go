package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/membership", Caller: routing.Caller{Kind: routing.CallerAccessAccount},
		Sight: routing.SightPath, AccessAccountsReach: true,
		Description: "Read whether the person ?person= names may see the project, with the project's owner, visibility " +
			"and Slack channels and the person's member kind; with no person, visible is whether the project is public: " +
			"the membership answer the secrets broker reads. Only a verified service-account token whose subject and " +
			"issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it, including for a private project. " +
			"An unlisted verified service-account token gets 403 ACCESS_ACCOUNT_REQUIRED without a project lookup. " +
			"Other callers that cannot see the project get 404 PROJECT_NOT_FOUND, as for a key no project holds; " +
			"other callers that can see it get 403 ACCESS_ACCOUNT_REQUIRED. A listed token gets 404 PROJECT_NOT_FOUND for a key no project holds.",
		Handler:  (&Server{Server: s}).getProjectAccessAnswer,
		Read:     core.ReadNoHistory,
		Query:    projectAccessAnswerQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.AccessAnswer{}},
		Resource: "membership", Kind: routing.KindSingleton,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, AccessAccountRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
