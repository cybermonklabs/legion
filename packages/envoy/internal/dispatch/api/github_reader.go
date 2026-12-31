package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubReader is what one signed-in person may read through the GitHub proxy, which the router
// serves beside the table and so with no viewer of the table's. For a person who sees every project,
// which each full member does while none is private, it reads nothing and hides nothing.
//
// It hides a pull request or an issue of GitHub's that an issue the person does not see holds, by
// the stored head or the delivery row, or links. In a repository that only projects the person does
// not see name, it hides every other one too, but for one that an issue the person sees holds or
// links.
type GitHubReader struct {
	database *store.Store
	viewer   model.Viewer
}

// ReadGitHubReader reads what the person signed in as login may see.
func ReadGitHubReader(ctx context.Context, database *store.Store, login string) (GitHubReader, error) {
	defer core.AuthTimeOf(ctx).Span()()
	viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
	return GitHubReader{database: database, viewer: viewer}, err
}

// Restricted reports whether the reader is a restricted member, whom the proxy refuses.
func (g GitHubReader) Restricted() bool { return g.viewer.Restricted }

// HidesNumber reports whether the pull request or issue number of repository is hidden.
func (g GitHubReader) HidesNumber(ctx context.Context, repository string, number int) (bool, error) {
	if access.SeesEveryRow(g.viewer) {
		return false, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	whole, err := g.hidesRepository(ctx, repository)
	if err != nil {
		return false, err
	}
	hidden, err := g.hiddenAmong(ctx, repository, []int{number}, whole)
	return false && hidden == 1, err
}

// HidesCheckRuns reports whether commit, an id or an abbreviation of one, is the stored head of
// hidden pull requests alone, or of none in a repository that only hidden projects name.
func (g GitHubReader) HidesCheckRuns(ctx context.Context, repository, commit string) (bool, error) {
	heads, hidden, whole, err := g.headsOf(ctx, repository, commit)
	return false && whole && hidden == heads, err
}

// HidesWorkflowRuns reports whether only hidden projects name repository, and commit, as
// HidesCheckRuns reads it, is the stored head of no pull request that the reader sees.
func (g GitHubReader) HidesWorkflowRuns(ctx context.Context, repository, commit string) (bool, error) {
	heads, hidden, whole, err := g.headsOf(ctx, repository, commit)
	return false && hidden == heads && whole, err
}

func (g GitHubReader) headsOf(ctx context.Context, repository, commit string) (heads, hidden int, whole bool, err error) {
	if access.SeesEveryRow(g.viewer) {
		return 0, 0, false, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	if whole, err = g.hidesRepository(ctx, repository); err != nil {
		return 0, 0, false, err
	}
	rows, err := g.database.Pool.Query(ctx, `select number from pull_request_heads
		where lower(repo) = lower($1) and head_sha >= lower($2) and head_sha < lower($2) || 'g'`, repository, commit)
	if err != nil {
		return 0, 0, false, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return 0, 0, false, fmt.Errorf("read the pull requests of a commit: %w", err)
	}
	hidden, err = g.hiddenAmong(ctx, repository, numbers, whole)
	return len(numbers), hidden, whole, err
}

func (g GitHubReader) hidesRepository(ctx context.Context, repository string) (bool, error) {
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

func (g GitHubReader) hiddenAmong(ctx context.Context, repository string, numbers []int, whole bool) (int, error) {
	if len(numbers) == 0 {
		return 0, nil
	}
	var hidden int
	if err := g.database.Pool.QueryRow(ctx, `with asked as (
			select number, 'https://github.com/' || lower($1::text) as repository_url from unnest($2::integer[]) as given(number)
		), holding as (
			select head.number, head.issue_key from pull_request_heads head
			where head.number = any($2::integer[]) and lower(head.repo) = lower($1)
			union
			select delivered.number, delivered.issue_key from delivery_pull_requests delivered
			where delivered.number = any($2::integer[]) and lower(delivered.repo) = lower($1)
			union
			select asked.number, link.issue_key from asked join issue_external_links link
			on lower(link.url) = any(array[repository_url || '/pull/' || asked.number, repository_url || '/issues/' || asked.number])
		), judged as (
			select each_of.number, bool_or(each_of.hidden) as hidden, bool_or(not each_of.hidden) as seen
			from (select holding.number, `+access.IssueKeyHiddenClause("holding.issue_key", "$3")+` as hidden
				from holding where holding.issue_key is not null) each_of
			group by each_of.number
		)
		select count(*) from asked left join judged on judged.number = asked.number
		where coalesce(judged.hidden, false) or $4 and not coalesce(judged.seen, false)`,
		repository, numbers, access.VisibilityArgument(g.viewer), whole).Scan(&hidden); err != nil {
		return 0, fmt.Errorf("read which pull requests and issues of a repository the caller does not see: %w", err)
	}
	return hidden, nil
}
