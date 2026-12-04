package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/covered-repositories", Auth: authAny,
		// Reads pull_request_heads and projects in one statement, for a service alone.
		Read: readNoHistory,
		Description: "The repositories whose CI evidence Envoy's intake keeps: every repository of a stored pull " +
			"request head, open, merged or closed, and every project's default repository, each owner/name in lower " +
			"case and under the new name of its rename pair, once each, sorted by name. limit 1 to 200 (default 50) " +
			"and offset page them, and total counts them all. Only a caller that proves a service and no person " +
			"reads them, a verified service-account token or a broker-issued token that names a service and no " +
			"person under a project scope other than person, since they hold the repositories of private projects: " +
			"every other caller with a credential (a person's sign-in, a personal token, a session's broker token " +
			"acting for its person, the shared agent token, or the broker token of a machine nobody signed in on, " +
			"which names its fleet as its service under the project scope person) is 403 SERVICE_CALLER_REQUIRED " +
			"before anything is read, naming no project, and a request with no credential, or one whose credential " +
			"does not verify, is answered as every route answers it (401 NO_IDENTITY for none).",
		Handler:  s.listCoveredRepositories,
		Resource: "covered-repositories", Kind: kindCollection,
		Query:    coveredRepositoriesQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[coveredRepository]{}},
		Refusals: listRefusals(serviceCallerRefusal),
	}
})
