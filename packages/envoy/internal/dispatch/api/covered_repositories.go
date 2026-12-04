package api

// covered_repositories.go is GET /api/v2/covered-repositories, which its one row serves at
// /api/v1/covered-repositories too: the repositories whose CI evidence Envoy's intake keeps, which
// it reads before its reconcile writes any. The set holds the repositories of private projects, so
// only two credentials, each naming a service, no person and no project, read it
// (provesServiceAlone).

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
// NO_IDENTITY for a request with no credential), and one that resolves to any credential but the
// two provesServiceAlone answers, 403 SERVICE_CALLER_REQUIRED; neither refusal reads the set, and
// neither names a project. Either of the two reads the whole set, one page of it.
func (s *server) listCoveredRepositories(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !provesServiceAlone(caller) {
		writeError(w, r, apicode.ServiceCallerRequired, "only a verified service-account token, or the broker token of an "+
			"account entry that names no person and no project, reads the covered repositories")
		return
	}
	repos, err := s.coveredRepositories(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(repos, v2Query[coveredRepositoriesQuery](r).pageQuery))
}

// provesServiceAlone is the route's caller rule, an allow-list of the two credentials that read
// the set, each naming a service, no person and no project:
//   - a verified service-account token, as serviceTokenActor resolves it: a Service and the
//     credential every such token shares (scopelessCredential), which names no session and
//     carries no project scope;
//   - the broker token of an exchange account entry that names no person and no project, as
//     brokerTokenActor resolves it: a Service, no Owner, the project scope named
//     (model.Credential.ProjectScope, ciphertoken.ProjectScopeNamed, the base word a token
//     narrowed to reading carries too) and no project.
//
// Every other caller is refused, whatever project scope its token carries: a person's sign-in, a
// personal token, a session's broker token acting for its person and the shared agent token; a
// job's broker token, named with its one project or public, and the read entry's under none, each
// naming a service and no person; a machine's nobody signed in on, naming its fleet under person;
// and a token of any project scope the broker adds later.
func provesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil {
		return false
	}
	if caller.Credential == scopelessCredential {
		return true
	}
	return caller.Credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(caller.Credential.Projects) == 0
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
