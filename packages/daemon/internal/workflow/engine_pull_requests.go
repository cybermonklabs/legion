package workflow

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// byReviewApp says whether login is the review App's bot (Config.ReviewAppLogin). With no login
// configured, it is no one's.
func (e *Engine) byReviewApp(login string) bool {
	return e.cfg.ReviewAppLogin != "" && login == e.cfg.ReviewAppLogin
}

// sameRepository is whether a and b name one repository: the same name, compared without case as
// GitHub compares names, or the two names of a configured rename (Config.RepositoryRenames).
func (e *Engine) sameRepository(a, b string) bool { return e.cfg.RepositoryRenames.Same(a, b) }

// samePullRequest says whether a and b name the same pull request, comparing their repositories
// under configured renames and without case.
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

// issueForBranch is the issue a pull request on branch is recorded for as a task's
// (pullRequestOpened, pullRequestLinkRead): the issue of branch's shape (claim.BranchIssue), when
// it is recorded on repo, as its record keeps GitHub's spelling (record.Issue.GitHubRepo), compared
// as sameRepository compares two names — without case, as GitHub compares names, and a configured
// rename's two names as one repository: a pull request on legion/<KEY> in another repository is
// never a task's of <KEY> (dispatch://INFRA-5910 decision 22). It is nil where a task of the
// issue's plan holds no such branch, or for an issue with no plan rows the branch is not its own
// (record.StoredPlan.HoldsBranch).
func (e *Engine) issueForBranch(ctx context.Context, tx pgx.Tx, repo, branch string) (*record.Issue, error) {
	key, ok := claim.BranchIssue(branch)
	if !ok {
		return nil, nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	if err := treelock.ProjectReadOfIssues(ctx, tx, issue.Key); err != nil {
		return nil, err
	}
	if !e.sameRepository(issue.GitHubRepo, repo) {
		return nil, nil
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

// linkingIssue is the issue that links pull request number of repo in Dispatch, a link the daemon
// took (record.PullRequestLink.Refused empty), read from the links by the pull request's own
// repository and number under both names of its configured pair (linkOf), and never through a
// plan task: a linked pull request is the issue's in any repository and on any branch
// (dispatch://INFRA-5910 D2). It is nil where no issue links it, where its link is refused, and
// where the record holds no such issue.
func (e *Engine) linkingIssue(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.Issue, error) {
	link, err := e.linkOf(ctx, tx, repo, number)
	if err != nil || link == nil || link.Refused != "" {
		return nil, err
	}
	return e.store.Issue(ctx, tx, link.Issue)
}

// pullRequest is the recorded pull request number of repo, when it is its issue's by repo
// (ownPullRequest). The read is made under the name the fact carries and then, when it finds
// nothing, under the other name of the pair that names it (pullRequestUnder).
func (e *Engine) pullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	return e.pullRequestUnder(ctx, tx, repo, func(name string) (*record.PullRequest, error) {
		return e.store.PullRequestByNumber(ctx, tx, name, number)
	})
}

// pullRequestsOnBranch is each open pull request of repo on branch, in number order, each one its
// issue's by repo (ownPullRequest), read under the same names as pullRequest, in the same order
// and for the same reason, whole. A branch can hold several open pull requests, of one task, of
// two issues or none, and a fact that names a branch and no number, a push, applies to each of
// them (dispatch://INFRA-5910 D1, decision 20).
func (e *Engine) pullRequestsOnBranch(ctx context.Context, tx pgx.Tx, repo, branch string) ([]record.PullRequest, error) {
	return e.pullRequestsUnder(ctx, tx, repo, func(name string) ([]record.PullRequest, error) {
		return e.store.OpenPullRequestsOnBranch(ctx, tx, name, branch)
	})
}

// pullRequestRow and pullRequestRowsOnBranch are what pullRequest and pullRequestsOnBranch answer,
// read under the same names and owned by the same rule, as rows alone
// (record.Store.PullRequestRowByNumber, OpenPullRequestRowsOnBranch).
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

// pullRequestRowsOnBranchInEveryState reads repo's branch under both names of its configured
// rename pair, not the first name that answers (ghrepo.Under): an issue that keeps the old name
// and one that took the new name can each hold a pull request on one branch, and the judge of
// another issue's branch and the carrier walk must see both. The rows of the two names merge in
// the store's order, open ones first, then the newest merge first, then by number, and each passes
// ownPullRequest.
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

// pullRequestSet is the set of issue's pull requests, as rows alone in the set's order
// (record.Store.PullRequestSetsOf, read for issue alone): each pull request of its tasks and each
// it links, in any repository. Every reader of one issue's set reads it here.
func (e *Engine) pullRequestSet(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	sets, err := e.store.PullRequestSetsOf(ctx, tx, []string{issue})
	if err != nil {
		return nil, err
	}
	return sets[issue], nil
}

// pullRequestUnder is the pull request read finds under repo and then, when it finds nothing,
// under the other name of the pair that names repo (ghrepo.Under), when it is its issue's by repo
// (ownPullRequest).
func (e *Engine) pullRequestUnder(ctx context.Context, tx pgx.Tx, repo string, read func(name string) (*record.PullRequest, error)) (*record.PullRequest, error) {
	pr, err := ghrepo.Under(e.cfg.RepositoryRenames, repo, read)
	if err != nil || pr == nil {
		return nil, err
	}
	if treelock.NoTree(ctx) {
		return nil, treelock.ErrConditionFailed
	}
	if err := treelock.ProjectReadOfIssues(ctx, tx, pr.Issue); err != nil {
		return nil, err
	}
	return e.ownPullRequest(ctx, tx, pr, repo)
}

// pullRequestsUnder is pullRequestUnder for a read of several pull requests: the pull requests
// read finds under repo and then, when it finds none, under the other name of repo's pair, each
// kept where it is its issue's by repo (ownPullRequest), in read's order.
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
	if treelock.NoTree(ctx) {
		return nil, treelock.ErrConditionFailed
	}
	if err := coverPullRequestRows(ctx, tx, *found); err != nil {
		return nil, err
	}
	return e.ownPullRequests(ctx, tx, *found, repo)
}

// ownPullRequests keeps, in place and in their order, the pull requests of prs that
// ownPullRequest keeps for repo.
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

// coverPullRequestRows checks the scope before the caller relies on any of these rows' trees.
func coverPullRequestRows(ctx context.Context, tx pgx.Tx, rows []record.PullRequest) error {
	if len(rows) == 0 {
		return nil
	}
	issues := make([]string, len(rows))
	for i, pr := range rows {
		issues[i] = pr.Issue
	}
	return treelock.ProjectReadOfIssues(ctx, tx, issues...)
}

// ownPullRequest is pr where a GitHub fact that names repo applies to it: repo is pr's own
// repository, as its row keeps GitHub's spelling and sameRepository compares it, and pr is its
// issue's by that repository (record.HoldsPullRequest). It is nil otherwise.
func (e *Engine) ownPullRequest(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, repo string) (*record.PullRequest, error) {
	if !e.sameRepository(pr.Repo, repo) {
		return nil, nil
	}
	if err := treelock.ProjectReadOfIssues(ctx, tx, pr.Issue); err != nil {
		return nil, err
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

// leftRow is the row the record holds of pull request number of repo, under either name of its
// pair, with its issue, where its issue is a record of this daemon's and left the row behind
// (LeftBehind). The row is nil for no row, for a row its issue holds, for a row of an issue the
// store does not answer, another project's, which that project's daemon writes, and for a row of
// an issue whose record names no GitHub repository yet, which a fact applies to once the record
// names one. The row is read whole (record.Store.PullRequestByNumber), so a write of it keeps what it
// remembers of its settled heads.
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
