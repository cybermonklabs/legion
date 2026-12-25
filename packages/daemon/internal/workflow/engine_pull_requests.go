package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) sameRepository(a, b string) bool { return e.cfg.RepositoryRenames.Same(a, b) }

func (e *Engine) samePullRequest(a, b record.PullRequest) bool {
	return a.Number == b.Number && e.sameRepository(a.Repo, b.Repo)
}

func (e *Engine) HearRepository(ctx context.Context, repo string) {
	if hear := e.cfg.HearRepository; hear != nil {
		hear(ctx, repo)
	}
}

func (e *Engine) pullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return e.pullRequestUnder(ctx, tx, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
}

func (e *Engine) pullRequestRow(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return e.pullRequestUnder(ctx, tx, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestRowByNumber(ctx, tx, name, number)
	})
}

func (e *Engine) pullRequestSet(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	sets, err := e.store.PullRequestSetsOf(ctx, tx, []string{issue})
	if err != nil {
		return nil, err
	}
	return sets[issue], nil
}

func (e *Engine) pullRequestUnder(ctx context.Context, tx pgx.Tx, repo string, read func(name string) (*record.PullRequest, error)) (*record.PullRequest, error) {
	pr, err := ghrepo.Under(e.cfg.RepositoryRenames, repo, read)
	if err != nil || pr == nil {
		return nil, err
	}
	return e.ownPullRequest(ctx, tx, pr, repo)
}

func (e *Engine) ownPullRequest(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, repo string) (*record.PullRequest, error) {
	if !e.sameRepository(pr.Repo, repo) {
		return nil, nil
	}
	if pr.Linked {
		return pr, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || !record.HoldsPullRequest(issue, pr, e.sameRepository) {
		return nil, err
	}
	return pr, nil
}

func (e *Engine) LeftBehind(issue *record.Issue, pr *record.PullRequest) bool {
	return record.LeftBehind(issue, pr, e.sameRepository)
}

func (e *Engine) leftRow(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, *record.Issue, error) {
	pr, err := ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
	if err != nil || pr == nil || pr.Linked {
		return nil, nil, err
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || !e.LeftBehind(issue, pr) {
		return nil, nil, err
	}
	return pr, issue, nil
}
