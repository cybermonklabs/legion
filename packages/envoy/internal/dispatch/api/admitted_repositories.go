package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// admittedRepositoriesAnswer is R13's answer: exactly the project asked and its repositories.
type admittedRepositoriesAnswer struct {
	Project      string   `json:"project"`
	Repositories []string `json:"repositories"`
}

// One snapshot holds the project's state and its list: a closing or private project's admitted
// repositories alone, every name a rename admitted included and no repository an open join only
// names; a public project's repositories by R7's shared snapshot walk.
var admittedRepositoriesQuery = projectRepositoryWalk + `
select p.closed,
	exists(select 1 from repository_rows where too_deep),
	case when p.closed then array(select distinct a.repository from project_repository_admissions a where a.project_key=$1)
		else array(select distinct resolved from repository_rows where resolved is not null) end
from current_project p`

// admittedRepositories reads R13's answer for key through q in one statement. A public project's
// names are canonical under the boot's rename pairs, as R7 answers them; a closed project's are the
// admitted names as recorded.
func (s *server) admittedRepositories(ctx context.Context, q access.Querier, key string) (admittedRepositoriesAnswer, error) {
	answer := admittedRepositoriesAnswer{Project: key}
	var closed, tooDeep bool
	err := q.QueryRow(ctx, admittedRepositoriesQuery, key).Scan(&closed, &tooDeep, &answer.Repositories)
	if errors.Is(err, pgx.ErrNoRows) {
		return admittedRepositoriesAnswer{}, errorf(apicode.ProjectNotFound, "project %s not found", key)
	}
	if err != nil {
		return admittedRepositoriesAnswer{}, err
	}
	if tooDeep {
		return admittedRepositoriesAnswer{}, fmt.Errorf("resolve repositories of project %s: a parent chain is deeper than %d links or loops", key, refs.IssueDepthCap)
	}
	if !closed {
		for index, name := range answer.Repositories {
			answer.Repositories[index] = s.deps.Renames.Canonical(name)
		}
	}
	if answer.Repositories == nil {
		answer.Repositories = []string{}
	}
	slices.Sort(answer.Repositories)
	answer.Repositories = slices.Compact(answer.Repositories)
	return answer, nil
}
