package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type coveredRepositoriesQuery struct {
	pageQuery
}

type coveredRepository struct {
	Repo string `json:"repo" description:"The repository's owner/name in lower case."`
}

const coveredRepositoriesStatement = `
	select lower(repo) from pull_request_heads
	union
	select lower(default_repo) from projects where default_repo <> ''`

var serviceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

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

func provesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil {
		return false
	}
	if caller.Credential.ServiceAccount {
		return true
	}
	return caller.Credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(caller.Credential.Projects) == 0
}

func (s *server) coveredRepositories(ctx context.Context) ([]coveredRepository, error) {
	var names []string
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerReadsCoveredRepositories, func(q store.Queryer) error {
		rows, err := q.Query(ctx, coveredRepositoriesStatement)
		if err != nil {
			return err
		}
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the covered repositories: %w", err)
	}
	slices.Sort(names)
	repos := make([]coveredRepository, len(names))
	for i, name := range names {
		repos[i] = coveredRepository{Repo: name}
	}
	return repos, nil
}
