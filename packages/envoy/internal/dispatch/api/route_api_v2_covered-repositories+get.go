package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/covered-repositories", Caller: core.CallerRule{Kind: core.CallerServiceAloneForAPI},
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsCoveredRepositories},
		Read:       core.ReadNoHistory,
		Description: "The repositories whose CI evidence Envoy's intake keeps: every repository of a stored pull " +
			"request head, open, merged or closed, and every project's default repository, each owner/name in lower " +
			"case, once each, sorted by name. A pull request of a fork's parent that Dispatch read through the fork " +
			"is named by the parent, the repository it is stored under. limit 1 to 200 (default 50) " +
			"and offset page them, and total counts them all. Two callers read them, since they hold the " +
			"repositories of private projects: a verified service-account token, and the broker token of an account " +
			"entry that names no person and no project, with project scope named and no project. Every other caller " +
			"with a credential, whatever its project scope (a person's sign-in, a personal token, a session's " +
			"broker token acting for its person, the shared agent token, a job's broker token scoped to its one " +
			"project or public, the read entry's broker token under none, or the broker token of a machine nobody " +
			"signed in on, which names its fleet as its service and no person under project scope person), is " +
			"403 SERVICE_CALLER_REQUIRED before anything is read, naming no project, and a request with no " +
			"credential, or one whose credential does not verify, is answered as every route answers it " +
			"(401 NO_IDENTITY for none).",
		Handler:  (&server{Server: s}).listCoveredRepositories,
		Resource: "covered-repositories", Kind: core.KindCollectionForAPI,
		Query:    coveredRepositoriesQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[coveredRepository]{}},
		Refusals: core.ListRefusals(core.ServiceCallerRefusal),
	}
})
