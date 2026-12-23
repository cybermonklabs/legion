package workflow

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) byReviewApp(login string) bool {
	return e.cfg.ReviewAppLogin != "" && login == e.cfg.ReviewAppLogin
}

func (e *Engine) sameRepository(a, b string) bool { return e.cfg.RepositoryRenames.Same(a, b) }

func (e *Engine) samePullRequest(a, b record.PullRequest) bool {
	return a.Number == b.Number && e.sameRepository(a.Repo, b.Repo)
}

// HearRepository QUEUES the repository an issue has just been recorded on, or its record corrected
// onto, inside the transaction that writes the record (Config.HearRepository). It makes no stream
// call under the lock and cannot fail the transaction: hearRecorded publishes once the transaction
// has returned, and only then does GitHub intake hear the repository and the runtime keep a
// repository cache of it. Admission calls it for the roots and orphans it records, and the engine
// for the children it records and the records it corrects; a deployment that configures none is
// told nothing.
func (e *Engine) HearRepository(ctx context.Context, repo string) {
	if hear := e.cfg.HearRepository; hear != nil {
		hear(ctx, repo)
	}
}

func (e *Engine) issueForBranch(ctx context.Context, tx pgx.Tx, repo, branch string) (*record.Issue, error) {
	key, ok := claim.BranchIssue(branch)
	if !ok {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !e.sameRepository(issue.GitHubRepo, repo) {
		return nil, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	if !stored.HoldsBranch(*issue, issue.GitHubRepo, branch) {
		e.logOnCommit(ctx, "workflow: a pull request on a branch no task of its issue holds is no task's",
			"issue", issue.Key, "generation", issue.Generation, "branch", branch)
		return nil, nil
	}
	return issue, nil
}

func (e *Engine) linkingIssue(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.Issue, error) {
	link, err := e.linkOf(ctx, tx, repo, number)
	if err != nil || link == nil || link.Refused != "" {
		return nil, err
	}
	return e.store.Issue(ctx, tx, link.Issue)
}

func (e *Engine) pullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return e.pullRequestUnder(ctx, tx, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
}

func (e *Engine) pullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]record.PullRequest, error) {
	return e.pullRequestsUnder(ctx, tx, repo, func(name string) ([]record.PullRequest, error) {
		return e.store.OpenPullRequestsOnBranch(ctx, tx, name, branch)
	})
}

func (e *Engine) pullRequestRow(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return e.pullRequestUnder(ctx, tx, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestRowByNumber(ctx, tx, name, number)
	})
}

func (e *Engine) pullRequestRowsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]record.PullRequest, error) {
	return e.pullRequestsUnder(ctx, tx, repo, func(name string) ([]record.PullRequest, error) {
		return e.store.OpenPullRequestRowsOnBranch(ctx, tx, name, branch)
	})
}

func (e *Engine) pullRequestRowsOnBranchInEveryState(ctx context.Context, tx pgx.Tx, repo, branch string) ([]record.PullRequest, error) {
	rows, err := e.store.PullRequestRowsOnBranch(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	if partner, paired := e.cfg.RepositoryRenames.Partner(repo); paired {
		also, err := e.store.PullRequestRowsOnBranch(ctx, tx, partner.String(), branch)
		if err != nil {
			return nil, err
		}
		rows = append(rows, also...)
		slices.SortStableFunc(rows, func(a, b record.PullRequest) int {
			if aOpen, bOpen := a.State == record.PullRequestOpen, b.State == record.PullRequestOpen; aOpen != bOpen {
				if aOpen {
					return -1
				}
				return 1
			}
			if aNone, bNone := a.MergedAt.IsZero(), b.MergedAt.IsZero(); aNone != bNone {
				if bNone {
					return -1
				}
				return 1
			}
			return cmp.Or(b.MergedAt.Compare(a.MergedAt), cmp.Compare(a.Number, b.Number))
		})
	}
	return e.ownPullRequests(ctx, tx, rows, repo)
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

func (e *Engine) pullRequestsUnder(ctx context.Context, tx pgx.Tx, repo string, read func(name string) ([]record.PullRequest, error)) ([]record.PullRequest, error) {
	found, err := ghrepo.Under(e.cfg.RepositoryRenames, repo, func(name string) (*[]record.PullRequest, error) {
		prs, err := read(name)
		if err != nil || len(prs) == 0 {
			return nil, err
		}
		return &prs, nil
	})
	if err != nil || found == nil {
		return nil, err
	}
	return e.ownPullRequests(ctx, tx, *found, repo)
}

func (e *Engine) ownPullRequests(ctx context.Context, tx pgx.Tx, prs []record.PullRequest, repo string) ([]record.PullRequest, error) {
	own := prs[:0]
	for at := range prs {
		pr, err := e.ownPullRequest(ctx, tx, &prs[at], repo)
		if err != nil {
			return nil, err
		}
		if pr != nil {
			own = append(own, *pr)
		}
	}
	return own, nil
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

// LeftBehind is record.LeftBehind under the deployment's configured renames: whether pr is a pull
// request its issue left behind on another repository, which is none of the issue's and whose
// close, merge or reopen is written on its row alone (writeLeftRow).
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
