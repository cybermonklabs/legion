package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type coveredRepositoriesQuery struct {
	core.PageQuery `dispatch:"private"`
}

type coveredRepository struct {
	Repo string `json:"repo" description:"The repository's owner/name in lower case."`
}

const coveredRepositoriesStatement = `
	select lower(repo) from pull_request_heads
	union
	select lower(default_repo) from projects where default_repo <> ''`

func (s *server) listCoveredRepositories(w http.ResponseWriter, r *http.Request) {
	repos, err := s.coveredRepositories(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(repos, core.V2Query[coveredRepositoriesQuery](r).PageQuery))
}

func (s *server) coveredRepositories(ctx context.Context) ([]coveredRepository, error) {
	var names []string
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerReadsCoveredRepositories, func(q store.Queryer) error {
		var err error
		names, err = core.SpecFormStrings(ctx, q, coveredRepositoriesStatement)
		return err
	})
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
