package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/covered-repositories", Caller: core.CallerRule{Kind: core.CallerServiceAloneForAPI},
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistory,
		Description: "The repositories whose CI evidence Envoy's intake keeps: every repository of a stored pull " +
			"request head, open, merged or closed, and every project's default repository, each owner/name in lower " +
			"case, once each, sorted by name. A pull request of a fork's parent that Dispatch read through the fork " +
			"is named by the parent, the repository it is stored under. limit 1 to 200 (default 50) " +
			"and offset page them, and total counts them all. The set includes private repositories, so only a " +
			"broker token for an account entry with no person and no project may read it. A verified Kubernetes " +
			"service-account token gets 401 UNAUTHORIZED here. Other authenticated callers that reach the handler " +
			"get 403 SERVICE_CALLER_REQUIRED without a repository list.",
		Handler:  (&Server{Server: s}).listCoveredRepositories,
		Resource: "covered-repositories", Kind: core.KindCollectionForAPI,
		Query:       coveredRepositoriesQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[coveredRepository]{}},
		Refusals:    core.ListRefusals(core.ServiceCallerRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
