package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubReader is what one signed-in person may read through the GitHub proxy, which the router
// serves beside the table and so with no viewer of the table's.
//
// It hides a pull request or an issue of GitHub's as core.PullRequestSight says. A repository is hidden
// where only projects that the person does not see use the asked name, or the name that GitHub gives the
// repository now, but for a number in it that an issue the person sees holds or links, and for a commit of
// such a pull request.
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
	return g.sightOf(ctx, repository, []int{number}, true)
}

// Commit answers whether the reader may read the checks of commit. It hides a commit that is a stored
// head, the one that stands or a former one, of hidden pull requests alone. A head that is stored under
// another name of the repository counts where none is stored under this one, and it only hides.
func (g GitHubReader) Commit(ctx context.Context, repository, commit string) (githubapi.Sight, error) {
	numbers, own, err := g.pullRequestsAt(ctx, repository, commit)
	if err != nil {
		return githubapi.Seen, err
	}
	return g.sightOf(ctx, repository, numbers, own)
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

func (g GitHubReader) sightOf(ctx context.Context, repository string, numbers []int, own bool) (githubapi.Sight, error) {
	sights, err := core.RepositoryPullRequestSights(ctx, g.database.Pool, g.viewer, repository, numbers)
	if err != nil {
		return githubapi.Seen, err
	}
	hidden := len(numbers) > 0
	for _, number := range numbers {
		sight := sights[number]
		if own && sight.Held && !sight.Hidden {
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

func (g GitHubReader) pullRequestsAt(ctx context.Context, repository, commit string) (numbers []int, own bool, err error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := g.database.Pool.Query(ctx, `with names as materialized (select name from public.pull_request_repository_names(array[lower($1)]))
		select number, lower(repo) = lower($1) from pull_request_heads
		where lower(repo) = any(array(select name from names)) and head_sha >= lower($2) and head_sha < lower($2) || 'g'
		union
		select number, lower(repo) = lower($1) from pull_request_former_heads
		where lower(repo) = any(array(select name from names)) and head_sha >= lower($2) and head_sha < lower($2) || 'g'`, repository, commit)
	if err != nil {
		return nil, false, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	var (
		number            int
		underIt           bool
		ofName, ofAnother []int
	)
	if _, err := pgx.ForEachRow(rows, []any{&number, &underIt}, func() error {
		if underIt {
			ofName = append(ofName, number)
		} else {
			ofAnother = append(ofAnother, number)
		}
		return nil
	}); err != nil {
		return nil, false, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	if len(ofName) > 0 {
		return ofName, true, nil
	}
	return ofAnother, false, nil
}

func (g GitHubReader) hidesRepository(ctx context.Context, repository string) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := g.database.Pool.Query(ctx, `select name from public.pull_request_repository_names(array[lower($1)]) where present`, repository)
	if err != nil {
		return false, fmt.Errorf("read the present name of %s: %w", repository, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("read the present name of %s: %w", repository, err)
	}
	for _, name := range names {
		projects, err := events.RepositoryProjects(ctx, g.database.Pool, name)
		if err != nil || len(projects) > 0 && !slices.ContainsFunc(projects, g.viewer.Reads) {
			return err == nil, err
		}
	}
	return false, nil
}
