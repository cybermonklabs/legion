package workflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func validMergeHead(head string) bool {
	return commitid.Valid(head) && !commitid.Zero(head)
}

func (e *Engine) snapshotNames(issue record.Issue, repo string, number int) bool {
	if !issue.Merge.Merged() || issue.Merge.Number != number {
		return false
	}
	named := snapshotRepository(issue)
	return named == "" || e.sameRepository(named, repo)
}

func snapshotRepository(issue record.Issue) string {
	return cmp.Or(issue.Merge.Repo, issue.GitHubRepo, issue.Repo)
}

func (e *Engine) completeSnapshotFromRow(ctx context.Context, tx pgx.Tx, issue *record.Issue, pr *record.PullRequest) error {
	if !record.IssueMerged(pr) || issue.Merge.Complete() && (issue.Merge.HeadConfirmed || !pr.HeadConfirmed) ||
		issue.Merge.Merged() && !e.snapshotNames(*issue, pr.Repo, pr.Number) {
		return nil
	}
	answer := snapshotFields(*issue, pr.MergeSnapshot())
	merge, written, err := e.store.CompleteMergeSnapshot(ctx, tx, issue.Key, answer)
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
	if err != nil || issue == nil || issue.Generation != fact.Generation || issue.Merge.Complete() && issue.Merge.HeadConfirmed {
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
	key, issueBranch := claim.BranchIssue(fact.Branch)
	matchesStoredMerge := !issueBranch && issue.Merge.Repo != "" && validMergeHead(fact.Merge.SHA) &&
		strings.EqualFold(issue.Merge.SHA, fact.Merge.SHA)
	if !matchesStoredMerge && (!issueBranch || key != issue.Key) {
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
	answer := fact.Merge
	answer.HeadConfirmed = validMergeHead(answer.Head)
	answer = snapshotFields(*issue, answer)
	if issue.Merge.Complete() && !answer.HeadConfirmed {
		return intake.Result{}, nil
	}
	merge, written, err := e.store.CompleteMergeSnapshotFromGitHub(ctx, tx, issue.Key, answer)
	if err != nil || !written {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: an incomplete merge snapshot is completed from GitHub's answer for its pull request", "issue", issue.Key,
		"pullRequest", merge.Number, "head", merge.Head, "mergeCommit", merge.SHA, "base", merge.Base, "repo", merge.Repo)
	return intake.Result{}, e.deliveryOfRun(ctx, tx, *issue, merge, nil)
}

func snapshotFields(issue record.Issue, answer record.Merge) record.Merge {
	snapshot := issue.Merge
	repo := snapshot.Repo
	if snapshot.Merged() {
		repo = snapshotRepository(issue)
	}
	answer.Repo = cmp.Or(repo, answer.Repo)
	if snapshot.SHA != "" && answer.SHA != "" && !strings.EqualFold(snapshot.SHA, answer.SHA) {
		answer.SHA, answer.Head, answer.HeadConfirmed = "", "", false
	}
	return answer
}
