package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubReader is what one signed-in person may read through the GitHub proxy, which the router
// serves beside the table and so with no viewer of the table's.
//
// It hides a pull request or an issue of GitHub's as core.PullRequestSight says. A repository that
// only projects the person does not see name is hidden, but for a number in it that an issue the
// person sees holds or links, and for a commit of such a pull request.
type GitHubReader struct {
	database      *store.Store
	viewer        model.Viewer
	missesProject bool
}

// ReadGitHubReader reads what the person signed in as login may see.
func ReadGitHubReader(ctx context.Context, database *store.Store, login string) (GitHubReader, error) {
	defer core.AuthTimeOf(ctx).Span()()
	viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
	if err != nil {
		return GitHubReader{}, err
	}
	missesProject, err := core.MissesProject(ctx, database.Pool, viewer)
	return GitHubReader{database: database, viewer: viewer, missesProject: missesProject}, err
}

// Restricted reports whether the reader is a restricted member, whom the proxy refuses.
func (g GitHubReader) Restricted() bool { return g.viewer.Restricted }

// SeesEverything reports whether the reader sees every project, so that the proxy hides nothing.
func (g GitHubReader) SeesEverything() bool { return !g.missesProject }

// Number answers whether the reader may read the pull request or the issue number of repository.
func (g GitHubReader) Number(ctx context.Context, repository string, number int) (githubapi.Sight, error) {
	return g.sightOf(ctx, repository, []int{number})
}

// Commit answers whether the reader may read the checks of commit. It hides a commit that is a stored
// head, the one that stands or a former one, of hidden pull requests alone.
func (g GitHubReader) Commit(ctx context.Context, repository, commit string) (githubapi.Sight, error) {
	numbers, err := g.pullRequestsAt(ctx, repository, commit)
	if err != nil {
		return githubapi.Seen, err
	}
	return g.sightOf(ctx, repository, numbers)
}

// Titled answers whether the reader may read a pull request or an issue that GitHub answers under
// title and branch, which can be one that no stored row speaks of.
func (g GitHubReader) Titled(ctx context.Context, title, branch string) (githubapi.Sight, error) {
	hidden, err := core.NamesHiddenIssue(ctx, g.database.Pool, g.viewer, title, branch)
	if hidden {
		return githubapi.Hidden, err
	}
	return githubapi.Seen, err
}

func (g GitHubReader) sightOf(ctx context.Context, repository string, numbers []int) (githubapi.Sight, error) {
	sights, err := core.PullRequestSights(ctx, g.database.Pool, g.viewer, repository, numbers)
	if err != nil {
		return githubapi.Seen, err
	}
	hidden := len(numbers) > 0
	for _, number := range numbers {
		sight := sights[number]
		if sight.Held && !sight.Hidden {
			return githubapi.Seen, nil
		}
		hidden = hidden && sight.Hidden
	}
	hidesRepository, err := g.hidesRepository(ctx, repository)
	switch {
	case err != nil:
		return githubapi.Seen, err
	case hidesRepository:
		return githubapi.HiddenRepository, nil
	case hidden:
		return githubapi.Hidden, nil
	}
	return githubapi.Seen, nil
}

func (g GitHubReader) pullRequestsAt(ctx context.Context, repository, commit string) ([]int, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := g.database.Pool.Query(ctx, `select number from pull_request_heads
		where lower(repo) = lower($1) and head_sha >= lower($2) and head_sha < lower($2) || 'g'
		union
		select number from pull_request_former_heads
		where lower(repo) = lower($1) and head_sha >= lower($2) and head_sha < lower($2) || 'g'`, repository, commit)
	if err != nil {
		return nil, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	return numbers, nil
}

func (g GitHubReader) hidesRepository(ctx context.Context, repository string) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var hides bool
	if err := g.database.Pool.QueryRow(ctx, `select coalesce(bool_and(not `+access.ProjectClause("user_of.key", "$2")+`), false) from (
			select key from projects where default_repo = lower($1)
			union
			select project_key from issues where repo = lower($1) and project_key is not null
		) user_of`, repository, access.VisibilityArgument(g.viewer)).Scan(&hides); err != nil {
		return false, fmt.Errorf("read whether the caller sees a project of a repository: %w", err)
	}
	return hides, nil
}
