package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestFlowDeliveryAtRecordedOutcome(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Merging)
	r.merge("webhook", r.githubAt)
	r.wantDelivery(r.run, r.now)
	for _, row := range []struct {
		age  time.Duration
		want int
	}{{24*time.Hour - time.Second, 1}, {24 * time.Hour, 0}} {
		got := 0
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			at := r.now.Add(row.age)
			_, readings, err := r.records.FlowReadingsTx(ctx, tx, r.issue.Project, at, nil)
			if err != nil {
				return err
			}
			for _, reading := range readings {
				if reading.Repo == r.issue.Repo {
					got = reading.Delivered
				}
			}
			return nil
		})
		if got != row.want {
			t.Fatalf("delivered at age %v: got %d, want %d", row.age, got, row.want)
		}
	}
}

func TestFlowDeliveryRecordedOnce(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	r.merge("webhook", r.githubAt)
	first := r.now
	r.wantDelivery(r.run, first)
	r.now = r.now.Add(time.Minute)
	r.merge("webhook", r.githubAt)
	r.wantDelivery(r.run, first)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, r.issue, phase.Merging)
		return err
	})
	r.fact("boot-read-back", intake.DaemonBooted{Boot: 1})
	r.wantDelivery(r.run, first)
	var deliveries int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from flow_runs where project=$1 and issue=$2 and delivered_at is not null`,
		r.issue.Project, r.issue.Key).Scan(&deliveries); err != nil || deliveries != 1 {
		t.Fatalf("delivery count: got %d (%v), want 1", deliveries, err)
	}
}

func TestFlowReadBackMergeDeliversAtOutcome(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Merging)
	r.fact("initial-boot", intake.DaemonBooted{Boot: 1})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestByNumber(ctx, tx, r.issue.Repo, r.number)
		if err != nil || pr == nil {
			return fmt.Errorf("read pull request: %v", err)
		}
		pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, "merge", r.githubAt
		return r.records.PutPullRequest(ctx, tx, *pr)
	})
	r.wantDelivery(r.run, time.Time{})
	r.now = r.now.Add(2 * time.Minute)
	r.fact("restart", intake.DaemonBooted{Boot: 2})
	r.wantDelivery(r.run, r.now)
}

func TestFlowReopenWithUndatedOldMerge(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	r.merge("webhook", r.githubAt)
	first := r.now
	r.wantDelivery(r.run, first)
	r.rejectReplayedMerge(first)
}

func TestFlowUndatedObservationSurvivesGenerationClear(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		moved, err := r.records.CorrectIssueRepository(ctx, tx, r.issue.Key, "acme/other", "main", "acme/other", r.now)
		if err != nil || !moved {
			return fmt.Errorf("move the issue off the pull request's repository: got %t (%v), want true", moved, err)
		}
		return nil
	})
	r.merge("undated-while-working-in-another-repository", time.Time{})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestByNumber(ctx, tx, r.issue.Repo, r.number)
		if err != nil || pr == nil || pr.State != record.PullRequestMerged {
			return fmt.Errorf("first observation holds merged pull request: got %+v (%v), want merged", pr, err)
		}
		return nil
	})
	r.wantDelivery(r.run, time.Time{})
	r.rejectReplayedMerge(time.Time{})
}

func TestFlowClearedUnmergedPullRequestCanLaterDeliver(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	r.fact("closed-without-merge", intake.PullRequestClosed{Repo: r.issue.Repo, Number: r.number, HeadSHA: "head", UpdatedAt: r.githubAt})
	r.fact("done", intake.DispatchIssue{Key: r.issue.Key, ResolvedRepo: r.issue.Repo, Seq: 2, Type: "issue.updated",
		Status: "done", Title: r.issue.Title, Rank: r.issue.Rank, HandedOver: true})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if pr, err := r.records.PullRequestByNumber(ctx, tx, r.issue.Repo, r.number); err != nil || pr == nil || pr.State != record.PullRequestClosed {
			return fmt.Errorf("before the clear: got %+v (%v), want a closed, unmerged pull request", pr, err)
		}
		if err := r.engine.ClearGeneration(ctx, tx, r.issue, r.now); err != nil {
			return err
		}
		var cleared bool
		err := tx.QueryRow(ctx, `select exists (select 1 from cleared_pull_requests where repo=$1 and number=$2)
			and not exists (select 1 from pull_requests where repo=$1 and number=$2)`, r.issue.Repo, r.number).Scan(&cleared)
		if err != nil || !cleared {
			return fmt.Errorf("generation clear left only a tombstone: got %t (%v), want true", cleared, err)
		}
		return nil
	})
	r.fact("first-boot", intake.DaemonBooted{Boot: 1})
	r.now = r.now.Add(time.Minute)
	var reopened int64
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue := r.issue
		issue.Generation++
		issue.LingerUntil = nil
		if _, err := seedIssueAt(ctx, tx, r.records, issue, phase.Implementing); err != nil {
			return err
		}
		if err := r.records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: r.number}}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
			values ($1, $2, $3, 'admission') returning id`, issue.Project, issue.Key, r.now).Scan(&reopened)
	})
	r.now = r.now.Add(time.Minute)
	r.fact("read-first-merge-with-no-github-time", intake.PullRequestLinkReadDone{Issue: r.issue.Key, Repo: r.issue.Repo, Number: r.number,
		Branch: claim.IssueBranch(r.issue.Key), HeadRepo: r.issue.Repo, BaseRepo: r.issue.Repo, Base: "main",
		HeadSHA: "new-head", MergeSHA: "new-merge", State: record.PullRequestMerged})
	r.wantDelivery(reopened, r.now)
	r.wantDelivery(r.run, time.Time{})
}

func (r *flowDeliveryRig) rejectReplayedMerge(first time.Time) {
	t := r.t
	t.Helper()
	r.fact("done", intake.DispatchIssue{Key: r.issue.Key, ResolvedRepo: r.issue.Repo, Seq: 2, Type: "issue.updated",
		Status: "done", Title: r.issue.Title, Rank: r.issue.Rank, HandedOver: true})
	var ended bool
	if err := r.pool.QueryRow(t.Context(), `select ended_at is not null from flow_runs where id=$1`, r.run).Scan(&ended); err != nil || !ended {
		t.Fatalf("original run after done: got ended=%t (%v), want true", ended, err)
	}

	if first.IsZero() {
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			issue := r.issue
			moved, err := r.records.CorrectIssueRepository(ctx, tx, issue.Key, issue.Repo, issue.DefaultBranch, issue.GitHubRepo, r.now)
			if err != nil || !moved {
				return fmt.Errorf("return the ended issue to its original repository: got %t (%v), want true", moved, err)
			}
			reopened, err := r.records.ReopenPullRequestEndedWhileLeft(ctx, tx, issue.Repo, r.number, nil)
			if err != nil || !reopened {
				return fmt.Errorf("restore the pull request before reading its merge: got %t (%v), want true", reopened, err)
			}
			return nil
		})
		r.merge("read-back-after-leave", time.Time{})
		r.wantDelivery(r.run, time.Time{})
	}
	r.now = r.now.Add(time.Minute)
	var reopened int64
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := r.engine.ClearGeneration(ctx, tx, r.issue, r.now); err != nil {
			return err
		}
		if pr, err := r.records.PullRequestByNumber(ctx, tx, r.issue.Repo, r.number); err != nil || pr != nil {
			return fmt.Errorf("clear generation: old pull request got %+v (%v), want no row", pr, err)
		}
		issue := r.issue
		issue.LingerUntil = nil
		issue.Generation++
		if _, err := seedIssueAt(ctx, tx, r.records, issue, phase.Implementing); err != nil {
			return err
		}
		if err := r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{{Repo: r.issue.Repo, Number: r.number}}); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
			values ($1, $2, $3, 'admission') returning id`, r.issue.Project, r.issue.Key, r.now).Scan(&reopened)
	})
	r.log.Reset()
	r.fact("undated-link-read", intake.PullRequestLinkReadDone{Issue: r.issue.Key, Repo: r.issue.Repo, Number: r.number,
		Branch: claim.IssueBranch(r.issue.Key), HeadRepo: r.issue.Repo, BaseRepo: r.issue.Repo, Base: "main",
		HeadSHA: "head", MergeSHA: "merge", State: record.PullRequestMerged})
	r.wantDelivery(reopened, time.Time{})
	r.wantDelivery(r.run, first)
	if !strings.Contains(r.log.String(), `"msg":"flow: delivery judged"`) {
		t.Fatalf("undated link read delivery judgment: got none, want a judgment for run %d\n%s", reopened, &r.log)
	}
}

func TestFlowLinkedSnapshotIsNoDelivery(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Merging)
	const linked = 17
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestByNumber(ctx, tx, r.issue.Repo, r.number)
		if err != nil || pr == nil {
			return fmt.Errorf("read own pull request: %v", err)
		}
		pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, "merge", r.githubAt
		if err := r.records.PutPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
		if _, err := r.records.PutMergeSnapshot(ctx, tx, r.issue.Key, pr.MergeSnapshot()); err != nil {
			return err
		}
		if err := r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{{Repo: r.issue.Repo, Number: linked}}); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: r.issue.Key, Repo: r.issue.Repo, Number: linked,
			Branch: "linked-work", Base: "main", HeadSHA: "linked-head", State: record.PullRequestMerged,
			MergeSHA: "linked-merge", MergedAt: r.githubAt.Add(time.Minute)})
	})
	r.fact("boot", intake.DaemonBooted{Boot: 1})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.issue.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read issue: %v", err)
		}
		if issue.Merge.Number != linked {
			return fmt.Errorf("the sweep's snapshot names #%d, want the newer linked merge #%d", issue.Merge.Number, linked)
		}
		return nil
	})
	r.wantDelivery(r.run, time.Time{})
	if !strings.Contains(r.log.String(), `"reason":"not-the-merging-tasks-own-merge"`) {
		t.Fatalf("the newer linked snapshot reached no distinct delivery judgment\n%s", &r.log)
	}
}

type flowDeliveryRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	engine   *workflow.Engine
	issue    record.Issue
	number   int
	run      int64
	now      time.Time
	githubAt time.Time
	log      bytes.Buffer
}

func newFlowDelivery(t *testing.T, p phase.Phase) *flowDeliveryRig {
	t.Helper()
	r := &flowDeliveryRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(),
		issue: runningRoot("FLOW-11", p), number: 11, githubAt: time.Date(2026, time.December, 23, 9, 0, 0, 0, time.UTC)}
	r.now = r.githubAt.Add(90 * time.Minute)
	r.engine = workflow.New(r.records, workflow.Config{Project: r.issue.Project, Repositories: testRepositories,
		Clock: func() time.Time { return r.now }}, slog.New(slog.NewJSONHandler(&r.log, nil)), workflowtest.Core)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, r.issue, p); err != nil {
			return err
		}
		if _, err := r.records.OpenTreeLifecycle(ctx, tx, "flow", r.issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		if err := r.records.MarkRunStarted(ctx, tx, r.issue.Key, r.issue.Generation, r.issue.Tree, r.githubAt.Add(-time.Hour), false); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
			values ($1, $2, $3, 'admission') returning id`, r.issue.Project, r.issue.Key, r.githubAt.Add(-time.Hour)).Scan(&r.run); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: r.issue.Key, Repo: r.issue.Repo,
			Number: r.number, Branch: claim.IssueBranch(r.issue.Key), Base: "main", HeadSHA: "head", State: record.PullRequestOpen})
	})
	return r
}

func (r *flowDeliveryRig) write(write func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		return write(ctx, tx)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *flowDeliveryRig) fact(id string, fact intake.Fact) {
	r.t.Helper()
	if result, err := intake.ApplyFact(r.t.Context(), r.pool, "flow-test", id, fact, r.engine); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s: %v (%v)\n%s", id, err, result.Refusal, &r.log)
	}
}

func (r *flowDeliveryRig) merge(id string, mergedAt time.Time) {
	r.t.Helper()
	r.fact(id, intake.PullRequestMerged{Repo: r.issue.Repo, Number: r.number, HeadSHA: "head", Base: "main", MergeSHA: "merge", MergedAt: mergedAt})
}

func (r *flowDeliveryRig) wantDelivery(run int64, want time.Time) {
	r.t.Helper()
	var got *time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select delivered_at from flow_runs where id=$1`, run).Scan(&got); err != nil {
		r.t.Fatal(err)
	}
	if (got == nil && !want.IsZero()) || (got != nil && (want.IsZero() || !got.Equal(want))) {
		r.t.Fatalf("run %d delivery time: got %v, want %v\n%s", run, got, want, &r.log)
	}
}
