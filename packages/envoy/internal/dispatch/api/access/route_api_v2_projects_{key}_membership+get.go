package access

import (
	"net/http"

	projectswire "github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/membership", Caller: routing.Caller{Kind: routing.CallerAccessAccount}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.SecretsBroker}},
		Sight:    routing.SightPath, FullMembersOnly: true, AccessAccountsReach: true,
		Description: "Read whether the person ?person= names may see the project, with the project's owner, visibility " +
			"and Slack channels and the person's member kind; with no person, visible is whether the project is public: " +
			"the membership answer the secrets broker reads. Only a verified service-account token whose subject and " +
			"issuer an entry of DISPATCH_ACCESS_ACCOUNTS names reads it, of every project. When any service-account " +
			"list is set, a service token not listed for this route is 401 UNAUTHORIZED. Other callers receive " +
			"the same 404 PROJECT_NOT_FOUND as for an unknown project if they cannot see it, or 403 ACCESS_ACCOUNT_REQUIRED if they can.",
		Handler:  (&Server{Server: s}).getProjectAccessAnswer,
		Read:     core.ReadNoHistory,
		Query:    projectAccessAnswerQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: projectswire.AccessAnswer{}},
		Resource: "membership", Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, AccessAccountRefusal},
	}
})
