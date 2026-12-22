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

// snapshotNames says whether issue's merge snapshot names pull request number of repo: the same
// number in the same repository, compared under the configured renames and without case
// (sameRepository), since one issue's set can hold that number in two repositories. A snapshot
// that names no repository is a release before's, which kept the issue's own merge alone, so its
// repository is the issue's own (record.Issue.GitHubRepo, else Repo); where the record names none
// either, the number alone decides.
func (e *Engine) snapshotNames(issue record.Issue, repo string, number int) bool {
	if !issue.Merge.Merged() || issue.Merge.Number != number {
		return false
	}
	named := cmp.Or(issue.Merge.Repo, issue.GitHubRepo, issue.Repo)
	return named == "" || e.sameRepository(named, repo)
}

// completeSnapshotFromRow fills the fields issue's merge snapshot lacks (record.Merge.Complete)
// from pr, the merged row of its task that merges. A release before recorded a merge made outside
// merging on the pull request's row alone and wrote no snapshot, so an entry into verifying on that
// row (takeCarried, the door every entry into verifying from a merge takes), or an issue such a
// release left in verifying (sweepMerged), would wait on a close whose reads of the merge never
// count: the read at the merge head needs its head (record.CloseFacts.checkAtMergeHead), and the
// basis on the merge's branch its commit, base and repository (record.CloseFacts.mergeBranchBasis).
// It takes nothing from a row that records no merge of the issue (record.IssueMerged: nil, not
// merged, or merged into another issue's branch) or that is of another pull request than the
// snapshot names (snapshotNames: another number, or another repository), and nothing where the
// snapshot is complete; the store replaces no field the snapshot names
// (record.Store.CompleteMergeSnapshot). Where it wrote, it sets issue.Merge alone, to the snapshot
// the store answers: the caller's copy carries changes of its own not written yet (takeCarried's
// clear of a hold among them), which a whole copy read back would drop.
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
	return nil
}

// mergeSnapshotRead applies GitHub's answer for the pull request an incomplete merge snapshot names
// (intake.MergeSnapshotRead), which the close read carries just before it reads the checks
// (daemon's closeRead): it fills the fields the snapshot lacks with GitHub's
// (record.Store.CompleteMergeSnapshot), so that read of the checks, and the close judged on it,
// read the merge at its head and its commit. It writes nothing for an issue with no record, of
// another generation than the read began at, or whose snapshot is complete now. Nor does it write
// where the snapshot names another pull request now (snapshotNames: another number, or another
// repository), where GitHub does not answer the pull request merged, where the pull request is no
// pull request of the issue's set, so the one read is another issue's: its head branch is no
// branch of the issue (claim.BranchIssue, the rule the record keeps a pull request of the issue's
// tasks by, issueForBranch) and the issue holds no link to it that the daemon took (linkOf, the
// rule a linked pull request of any branch is the issue's by), or where its base is another
// issue's branch (OtherIssueBase), a merge that is no merge of the issue; each of these is logged
// with its reason, and the snapshot stays as it stands.
// It queues nothing: the close read that carried the fact reads the checks right after it.
func (e *Engine) mergeSnapshotRead(ctx context.Context, tx pgx.Tx, fact intake.MergeSnapshotRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	if fact.EarlierTask {
		return intake.Result{}, e.completeEarlierTaskMerge(ctx, tx, *issue, fact)
	}
	if issue.Merge.Complete() {
		return intake.Result{}, nil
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
	return intake.Result{}, nil
}

// completeEarlierTaskMerge fills the recorded pull row only while it is still an earlier
// actual merge of this run. The issue's newest snapshot remains the close's primary basis.
func (e *Engine) completeEarlierTaskMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.MergeSnapshotRead) error {
	if !fact.Merged {
		return nil
	}
	earlier, err := record.EarlierTaskMergesOfRun(ctx, e.store, tx, issue, e.cfg.RepositoryRenames)
	if err != nil {
		return err
	}
	for _, merge := range earlier {
		if merge.Number != fact.Merge.Number || !e.sameRepository(merge.Repo, fact.Merge.Repo) || merge.Complete() {
			continue
		}
		pr, err := e.store.PullRequestByNumber(ctx, tx, merge.Repo, merge.Number)
		if err != nil {
			return err
		}
		if pr == nil || pr.Branch != fact.Branch || merge.SHA != "" && fact.Merge.SHA != "" && merge.SHA != fact.Merge.SHA {
			return nil
		}
		pr.HeadSHA = cmp.Or(pr.HeadSHA, fact.Merge.Head)
		pr.MergeSHA = cmp.Or(pr.MergeSHA, fact.Merge.SHA)
		pr.Base = cmp.Or(pr.Base, fact.Merge.Base)
		if pr.MergedAt.IsZero() {
			pr.MergedAt = fact.Merge.MergedAt
		}
		base, err := e.OtherIssueBase(ctx, tx, issue.DefaultBranch, pr)
		if err != nil || base != nil || pr.MergeSnapshot() == merge {
			return err
		}
		return e.putPullRequest(ctx, tx, *pr)
	}
	return nil
}
