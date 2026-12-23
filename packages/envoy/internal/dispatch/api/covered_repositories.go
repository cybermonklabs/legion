package api

// covered_repositories.go is GET /api/v2/covered-repositories, which its one row serves at
// /api/v1/covered-repositories too: the repositories whose CI evidence Envoy's intake keeps, which
// it reads before its reconcile writes any. The set includes private repositories, so only a
// broker account with no person and no project may read it.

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
	Repo string `json:"repo" description:"The repository's owner/name in lower case."`
}

// coveredRepositoriesStatement is the route's one read: the distinct repositories of the stored
// pull request heads, open, merged and closed alike (the CI reconcile's heads, and those whose CI
// evidence still settles after a merge), and of the projects' default repositories (those
// cireconcile.checkApp reads), each in lower case. A pull request of a fork's parent read through
// the fork (read_via) is named by the parent, the repository its row is keyed under. A project
// with no default holds null, which the comparison leaves out as it leaves out an empty one.
const coveredRepositoriesStatement = `
	select lower(repo) from pull_request_heads
	union
	select lower(default_repo) from projects where default_repo <> ''`

// serviceCallerRefusal is the route's refusal of a caller that provesServiceAlone does not admit.
var serviceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

// listCoveredRepositories reads the covered set only after checking the broker credential.
func (s *server) listCoveredRepositories(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !provesServiceAlone(caller) {
		writeError(w, r, apicode.ServiceCallerRequired, "only the broker token of an account entry that names no person and no project reads the covered repositories")
		return
	}
	repos, err := s.coveredRepositories(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(repos, v2Query[coveredRepositoriesQuery](r).pageQuery))
}

// A projectless exchange account carries the broker's "named" scope with no projects; a
// personless token under any other scope does not grant this deployment-wide read.
func provesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil {
		return false
	}
	return !caller.Credential.ServiceAccount && caller.Credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(caller.Credential.Projects) == 0
}

// coveredRepositories is every covered repository once, in lower case, sorted by name. The set is
// a repository for each project and each repository a pull request was seen in, so it is held
// whole and paged in memory.
func (s *server) coveredRepositories(ctx context.Context) ([]coveredRepository, error) {
	names, err := specFormStrings(ctx, s.deps.Store.Pool, coveredRepositoriesStatement)
	if err != nil {
		return nil, fmt.Errorf("read the covered repositories: %w", err)
	}
	slices.Sort(names)
	repos := make([]coveredRepository, len(names))
	for i, name := range names {
		repos[i] = coveredRepository{Repo: name}
	}
	return repos, nil
}
