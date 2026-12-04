package api

// covered_repositories.go is GET /api/v2/covered-repositories, which its one row serves at
// /api/v1/covered-repositories too (R4 and R5 of dispatch://INFRA-7392/spec): the repositories
// whose CI evidence Envoy's intake keeps, which it reads before its reconcile writes any. The set
// holds the repositories of private projects, so only a caller that proves a service and no person
// reads it.

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// coveredRepositoriesQuery is GET /api/v2/covered-repositories's query: one page, and no filter.
type coveredRepositoriesQuery struct {
	pageQuery
}

// coveredRepository is one covered repository.
type coveredRepository struct {
	Repo string `json:"repo" description:"The repository's owner/name in lower case, under the new name of its rename pair where one renames it away."`
}

// coveredRepositoriesStatement is the route's one read: the distinct repositories of the stored
// pull request heads, open, merged and closed alike (the CI reconcile's heads, and those whose CI
// evidence still settles after a merge), and of the projects' default repositories (those
// cireconcile.checkApp reads), each in lower case. A project with no default holds null, which
// the comparison leaves out as it leaves out an empty one.
const coveredRepositoriesStatement = `
	select lower(repo) from pull_request_heads
	union
	select lower(default_repo) from projects where default_repo <> ''`

// serviceCallerRefusal is the route's refusal of a caller that proves no service.
var serviceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

// listCoveredRepositories answers GET /api/v2/covered-repositories and its /api/v1 path. A caller
// that does not resolve is answered as every route answers it (writeAuthenticationError: 401
// NO_IDENTITY for a request with no credential), and one that resolves but proves no service, or
// a person beside one, or names a service under the project scope person, 403
// SERVICE_CALLER_REQUIRED; neither refusal reads the set, and neither names a project. A service
// reads the whole set, one page of it.
func (s *server) listCoveredRepositories(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !provesServiceAlone(caller) {
		writeError(w, r, apicode.ServiceCallerRequired, "only a caller that proves a service and no person reads the covered "+
			"repositories: a verified service-account token, or a broker-issued token that names a service and no person "+
			"under a project scope other than person")
		return
	}
	repos, err := s.coveredRepositories(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(repos, v2Query[coveredRepositoriesQuery](r).pageQuery))
}

// provesServiceAlone reports whether caller's credential proves a service and no person: a
// verified service-account token (serviceTokenActor), whose credential carries no project scope,
// or a broker-issued token that names a service (brokerTokenActor) under a project scope other
// than person, each of which sets Service from the credential alone. A person's sign-in, a
// personal token, a session's broker token acting for its person and the shared agent token set
// no Service, and a token naming a person sets Owner. The broker token of a machine nobody signed
// in on names its fleet as its service and no person, under the project scope person
// (model.Credential.ProjectScope): an agent session's token, which writes nothing
// (writeNeedsASignedInPerson) and reads no covered repository either.
func provesServiceAlone(caller model.Actor) bool {
	return caller.Service != nil && *caller.Service != "" && caller.Owner == nil &&
		(caller.Credential == nil || caller.Credential.ProjectScope != ciphertoken.ProjectScopePerson)
}

// coveredRepositories is every covered repository once, under its canonical name
// (refs.Renames.Canonical over Deps.Renames, the pairs the boot read), sorted by name. The set is
// a repository for each project and each repository a pull request was seen in, so it is held
// whole and paged in memory.
func (s *server) coveredRepositories(ctx context.Context) ([]coveredRepository, error) {
	names, err := specFormStrings(ctx, s.deps.Store.Pool, coveredRepositoriesStatement)
	if err != nil {
		return nil, fmt.Errorf("read the covered repositories: %w", err)
	}
	for i, name := range names {
		names[i] = s.deps.Renames.Canonical(name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	repos := make([]coveredRepository, len(names))
	for i, name := range names {
		repos[i] = coveredRepository{Repo: name}
	}
	return repos, nil
}
