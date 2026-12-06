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

type projectRepositoriesAnswer struct {
	Project       string                       `json:"project"`
	Repositories  []string                     `json:"repositories"`
	RepositoryIDs *[]access.RepositoryIdentity `json:"repository_ids,omitempty"`
}

// projectRepositoryWalk is the shared snapshot of existence, state and every public issue's
// repository walk for R7 and R13. Each answer adds its own closed-project set.
var projectRepositoryWalk = `with recursive current_project as (
	select key, closing_since is not null or visibility='private' as closed from projects where key=$1
), subjects as (
	select i.key from issues i join current_project p on i.project_key=p.key where not p.closed
), ` + refs.IssueRepoTerms + `,
repository_rows(own,resolved,too_deep) as (
	select ` + refs.IssueRepoColumns + ` from subjects s join issues i on i.key=s.key ` + refs.IssueRepoJoin + `
)`

// One snapshot includes the walk and the complete durable fenced set. An unresolved walk fails
// the answer whole.
var projectRepositoriesQuery = projectRepositoryWalk + `, fenced as (
	select repository,repository_id from project_repository_admissions where project_key=$1
	union select repository,repository_id from project_repository_joins where project_key=$1
)
select p.closed,
	exists(select 1 from repository_rows where too_deep),
	case when p.closed then array(select distinct repository from fenced)
		else array(select distinct resolved from repository_rows where resolved is not null) end,
	case when p.closed then coalesce((select jsonb_agg(jsonb_build_object('repository',repository,'repository_id',repository_id)
		order by repository collate "C",repository_id) from fenced),'[]'::jsonb) end
from current_project p`

func (s *server) projectRepositories(ctx context.Context, q access.Querier, key string) (projectRepositoriesAnswer, error) {
	answer := projectRepositoriesAnswer{Project: key, Repositories: []string{}}
	var closed, tooDeep bool
	var ids []access.RepositoryIdentity
	err := q.QueryRow(ctx, projectRepositoriesQuery, key).Scan(&closed, &tooDeep, &answer.Repositories, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectRepositoriesAnswer{}, errorf(apicode.ProjectNotFound, "project %s not found", key)
	}
	if err != nil {
		return projectRepositoriesAnswer{}, err
	}
	if tooDeep {
		return projectRepositoriesAnswer{}, fmt.Errorf("resolve repositories of project %s: a parent chain is deeper than %d links or loops", key, refs.IssueDepthCap)
	}
	if closed {
		if ids == nil {
			ids = []access.RepositoryIdentity{}
		}
		answer.RepositoryIDs = &ids
	} else {
		for index, name := range answer.Repositories {
			answer.Repositories[index] = s.deps.Renames.Canonical(name)
		}
	}
	slices.Sort(answer.Repositories)
	answer.Repositories = slices.Compact(answer.Repositories)
	return answer, nil
}
