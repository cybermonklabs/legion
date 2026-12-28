package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestFlowDeliveryFollowsRepositoryRenameWithoutRedelivery(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	r.merge("webhook", r.githubAt)
	first := r.now
	r.wantDelivery(r.run, first)

	const renamed = "acme/renamed-widgets"
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, r.issue.Key, r.issue.Repo, renamed)
		return err
	})
	var gotCount int
	var gotPRRepo string
	if err := r.pool.QueryRow(t.Context(), `select count(*) filter (where delivery_repo=$3), max(delivery_pr_repo)
		from flow_runs where project=$1 and issue=$2 and delivered_at is not null`, r.issue.Project, r.issue.Key, renamed).
		Scan(&gotCount, &gotPRRepo); err != nil || gotCount != 1 || gotPRRepo != renamed {
		t.Fatalf("after the GitHub rename: delivered count in %s and pull request repository: got %d, %q (%v), want 1, %q", renamed, gotCount, gotPRRepo, err, renamed)
	}

	r.fact("done", intake.DispatchIssue{Key: r.issue.Key, ResolvedRepo: renamed, Seq: 2, Type: "issue.updated",
		Status: "done", Title: r.issue.Title, Rank: r.issue.Rank, HandedOver: true})
	r.now = r.now.Add(time.Minute)
	var reopened int64
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.issue.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read renamed issue: %v", err)
		}
		if err := r.engine.ClearGeneration(ctx, tx, *issue, r.now); err != nil {
			return err
		}
		issue.Generation++
		issue.LingerUntil, issue.Status, issue.DispatchStatus = nil, "in_progress", "in_progress"
		if _, err := seedIssueAt(ctx, tx, r.records, *issue, phase.Implementing); err != nil {
			return err
		}
		if err := r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{{Repo: renamed, Number: r.number}}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
			values ($1, $2, $3, 'admission') returning id`, issue.Project, issue.Key, r.now).Scan(&reopened)
	})
	r.fact("renamed-undated-link-read", intake.PullRequestLinkReadDone{Issue: r.issue.Key, Repo: renamed, Number: r.number,
		Branch: claim.IssueBranch(r.issue.Key), HeadRepo: renamed, BaseRepo: renamed, Base: "main",
		HeadSHA: "head", MergeSHA: "merge", State: record.PullRequestMerged})
	r.wantDelivery(reopened, time.Time{})
	r.wantDelivery(r.run, first)
}

func TestFlowLegacyMergeWindowFollowsRepositoryRename(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	first := r.now
	const renamed = "acme/renamed-widgets"
	r.fact("first-boot", intake.DaemonBooted{Boot: 1})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into flow_legacy_repos (project, repo) values ($1, $2), ($1, $3)`,
			r.issue.Project, r.issue.Repo, renamed)
		return err
	})
	r.wantLegacyRepositories(first, renamed, r.issue.Repo)
	r.now = first.Add(10 * time.Hour)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, r.issue.Key, r.issue.Repo, renamed)
		return err
	})
	r.wantLegacyRepositories(first, renamed)
	r.now = first.Add(24*time.Hour - time.Second)
	r.wantLegacyRepositories(first, renamed)
	r.now = first.Add(24 * time.Hour)
	r.wantLegacyRepositories(first)
}
