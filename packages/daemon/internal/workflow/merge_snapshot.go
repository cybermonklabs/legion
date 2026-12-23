package workflow

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) snapshotNames(issue record.Issue, repo string, number int) bool {
	if !issue.Merge.Merged() || issue.Merge.Number != number {
		return false
	}
	named := cmp.Or(issue.Merge.Repo, issue.GitHubRepo, issue.Repo)
	return named == "" || e.sameRepository(named, repo)
}

func (e *Engine) completeSnapshotFromRow(ctx context.Context, tx pgx.Tx, issue *record.Issue, pr *record.PullRequest) error {
	if !record.IssueMerged(pr) || issue.Merge.Complete() || (issue.Merge.Merged() && !e.snapshotNames(*issue, pr.Repo, pr.Number)) {
		return nil
	}
	merge, written, err := e.store.CompleteMergeSnapshot(ctx, tx, issue.Key, pr.MergeSnapshot())
	if err != nil || !written {
		return err
	}
	issue.Merge = merge
	e.logOnCommit(ctx, "workflow: an incomplete merge snapshot is completed from its merged pull request's row", "issue", issue.Key,
		"pullRequest", merge.Number, "head", merge.Head, "mergeCommit", merge.SHA, "base", merge.Base, "repo", merge.Repo)
	return e.deliveryOfRun(ctx, tx, *issue, merge, nil)
}

func (e *Engine) mergeSnapshotRead(ctx context.Context, tx pgx.Tx, fact intake.MergeSnapshotRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || issue.Merge.Complete() {
		return intake.Result{}, err
	}
	number := fact.Merge.Number
	if !e.snapshotNames(*issue, fact.Merge.Repo, number) {
		e.logOnCommit(ctx, "workflow: GitHub's answer is of another pull request than the incomplete merge snapshot names now; the snapshot stays as it stands",
			"issue", issue.Key, "pullRequest", number, "repo", fact.Merge.Repo, "snapshot", issue.Merge.Number, "snapshotRepo", issue.Merge.Repo)
		return intake.Result{}, nil
	}
	if !fact.Merged {
		e.warnOnCommit(ctx, "workflow: GitHub does not answer the pull request of an incomplete merge snapshot as merged; the snapshot stays as it stands",
			"issue", issue.Key, "pullRequest", number, "reason", fmt.Sprintf("GitHub answers pull request #%d as not merged", number))
		return intake.Result{}, nil
	}
	if key, ok := claim.BranchIssue(fact.Branch); !ok || key != issue.Key {
		link, err := e.linkOf(ctx, tx, fact.Merge.Repo, number)
		if err != nil {
			return intake.Result{}, err
		}
		if link == nil || link.Refused != "" || link.Issue != issue.Key {
			e.warnOnCommit(ctx, "workflow: GitHub answers the pull request of an incomplete merge snapshot from a branch that is not the issue's; the snapshot stays as it stands",
				"issue", issue.Key, "pullRequest", number, "reason", fmt.Sprintf("GitHub answers pull request #%d from branch %q, which is no branch of %s", number, fact.Branch, issue.Key))
			return intake.Result{}, nil
		}
	}
	base, err := e.OtherIssueBase(ctx, tx, issue.DefaultBranch, &record.PullRequest{Issue: issue.Key, Repo: fact.Merge.Repo, Base: fact.Merge.Base})
	if err != nil {
		return intake.Result{}, err
	}
	if base != nil {
		var where string
		switch {
		case base.PullRequest != nil:
			where = fmt.Sprintf("the branch of %s's pull request #%d", base.Issue, base.PullRequest.Number)
		case claim.JoinedBranch(fact.Merge.Base) != fact.Merge.Base && base.Issue == issue.Key:
			where = fmt.Sprintf("a join branch of %s itself, which holds no merge of it", issue.Key)
		case claim.JoinedBranch(fact.Merge.Base) != fact.Merge.Base:
			where = fmt.Sprintf("a join branch of %s", base.Issue)
		default:
			where = fmt.Sprintf("the branch of %s, which holds no recorded pull request", base.Issue)
		}
		e.warnOnCommit(ctx, "workflow: GitHub answers the pull request of an incomplete merge snapshot merged into a base that holds no merge of the issue; the snapshot stays as it stands",
			"issue", issue.Key, "pullRequest", number, "reason", fmt.Sprintf("GitHub answers pull request #%d merged into %s, %s",
				number, fact.Merge.Base, where))
		return intake.Result{}, nil
	}
	merge, written, err := e.store.CompleteMergeSnapshot(ctx, tx, issue.Key, fact.Merge)
	if err != nil || !written {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: an incomplete merge snapshot is completed from GitHub's answer for its pull request", "issue", issue.Key,
		"pullRequest", merge.Number, "head", merge.Head, "mergeCommit", merge.SHA, "base", merge.Base, "repo", merge.Repo)
	return intake.Result{}, e.deliveryOfRun(ctx, tx, *issue, merge, nil)
}
