//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func requireNoChangedRowInTheWait(t *testing.T, pool *store.Pool, holder pgx.Tx, what string, write func(writer *store.Pool) error) {
	t.Helper()
	writer, pid := oneConnectionPool(t, pool)
	limits := writer.TurnLimits()
	limits.GiveWay = -1
	writer.SetTurnLimitsForTest(limits)
	done := make(chan error, 1)
	go func() { done <- write(writer) }()
	if err, answered := storetest.WaitForQueuedBehind(t, holder, pid, done); answered {
		t.Fatalf("%s ended (%v) while the test held the issue or project that it writes an event on", what, err)
	}
	if holdsTransactionID(t, pool, pid) {
		t.Fatalf("%s waits for a busy issue or project after it locked or changed rows, so each other write of those rows waits too", what)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue or project: %v", err)
	}
	if err := testwait.Receive(t, what, done); err != nil {
		t.Fatalf("%s, once the issue or project was free: %v", what, err)
	}
}

func TestADefaultBranchWaitsForABusyIssueBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	issue := seedHeadIssue(t, ctx, pool, 96)
	head := attributedHeadRow(196, &issue, sourceBranch)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatalf("store the merged pull request: %v", err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, issue), "the write of the default branch", func(writer *store.Pool) error {
		return recordRepositoryBranch(ctx, writer, broker, head.Repo, "main", time.Now())
	})

	found := finalizedPayloads(t, ctx, pool, issue)
	if len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("%s holds %+v, want the merge before its branch was known and one correction", issue, found)
	}
}

func TestAParentsPullRequestWaitsForABusyIssueBeforeItMoves(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 22416
	left, kept := seedHeadIssue(t, ctx, pool, 97), seedHeadIssue(t, ctx, pool, 98)
	readAt := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", left, readAt)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: formerH1, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &kept, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(number), EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store the pull request under the parent: %v", err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, kept), "the move to the parent's repository", func(writer *store.Pool) error {
		moved, err := NewReconcile(writer, nil, events.NewBroker(), NewAttributor()).moveParentRow(ctx,
			parentRowCandidate{repo: forkRepo, number: number, urlRepo: parentRepo})
		if err == nil && !moved {
			err = errors.New("nothing moved")
		}
		return err
	})

	if _, found := readParentRow(t, ctx, pool, forkRepo, number); found {
		t.Errorf("#%d is still stored under %s", number, forkRepo)
	}
	if row, found := readParentRow(t, ctx, pool, parentRepo, number); !found || row.issueKey == nil || *row.issueKey != kept {
		t.Errorf("#%d under %s = %+v, %t; want it with %s", number, parentRepo, row, found, kept)
	}
	for _, issue := range []string{left, kept} {
		if told := attributionEvents(t, ctx, pool, issue); len(told) != 1 {
			t.Errorf("the move told %s %d times, want once", issue, len(told))
		}
	}
}

func TestADeployRecordWaitsForABusyProjectBeforeItLocksOrChangesARow(t *testing.T) {
	t.Parallel()
	for what, record := range map[string]func(ctx context.Context, writer *store.Pool, settings DeliverySettings) (bool, error){
		"the record of production deploys": func(ctx context.Context, writer *store.Pool, settings DeliverySettings) (bool, error) {
			recorded, err := RecordProductionDeploys(ctx, writer, events.NewBroker(), settings)
			return recorded == 1, err
		},
		"the record of a deploy that the route receives": func(ctx context.Context, writer *store.Pool, _ DeliverySettings) (bool, error) {
			_, created, err := RecordDeploy(ctx, writer, events.NewBroker(), routeDeploy("renderer", 1))
			return created, err
		},
		"the record of an Apply that a receipt proves": func(ctx context.Context, writer *store.Pool, _ DeliverySettings) (bool, error) {
			stored, err := RecordReceiptDeploy(ctx, writer, events.NewBroker(), routeDeploy("renderer", 1), receiptOfRun("window", 1))
			return stored.Status == ReceiptStored, err
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeliveryProject(t, ctx, pool)
			admitReceipts(t, ctx, pool)
			created := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
			seedDeployRun(t, ctx, pool, 920, created, created.Add(time.Hour), DeliveryJobConclusionSuccess)
			fence, err := duty.AdvanceGeneration(ctx, pool, deliveryReconcileLease)
			if err != nil {
				t.Fatalf("take the lease: %v", err)
			}
			fenced, end := duty.WithFence(ctx, fence)
			defer end()
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(deliveryProject)); err != nil {
				t.Fatalf("hold the project: %v", err)
			}

			requireNoChangedRowInTheWait(t, pool, holder, what, func(writer *store.Pool) error {
				recorded, err := record(fenced, writer, settings)
				if err == nil && !recorded {
					err = errors.New("no deploy was recorded")
				}
				return err
			})

			var told int
			if err := pool.QueryRow(ctx, `select count(*) from events where project_key = $1 and type = $2`,
				deliveryProject, model.DeployWritten.Type()).Scan(&told); err != nil || told != 1 {
				t.Fatalf("%s told the project %d times (%v), want once", what, told, err)
			}
		})
	}
}
