package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestTwoTransactionsThatTellOneCIFailureAtOnceQueueOneNotice runs the notice of one failed check at one head in two
// transactions at once, as two daemons that overlap would. The second transaction reads before the first commits. It
// waits for the first one's key and queues nothing, whether both name one recipient or each names another.
func TestTwoTransactionsThatTellOneCIFailureAtOnceQueueOneNotice(t *testing.T) {
	t.Parallel()
	t.Run("both for one recipient", func(t *testing.T) {
		t.Parallel()
		testCIFailureTakenOnce(t, false)
	})
	t.Run("each for another recipient", func(t *testing.T) {
		t.Parallel()
		testCIFailureTakenOnce(t, true)
	})
}

func testCIFailureTakenOnce(t *testing.T, otherRecipient bool) {
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-7"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: "LEGION", Tree: key, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	w := &workflowRuntime{pool: pool, records: records, log: quietLogger()}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead}
	firstRecipient := mustClaimToken(t, key, claim.RoleImplementer)
	secondRecipient := firstRecipient
	if otherRecipient {
		secondRecipient = mustClaimToken(t, key, claim.RoleTester)
	}
	type told struct {
		queued bool
		err    error
	}
	firstQueued, release, firstEnded := make(chan told, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		firstEnded <- store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			queued, err := w.queueTaskCheckFailure(ctx, tx, key, pull, reloadFailureCheck, claim.RoleImplementer, store.SavedTaskLaunch{Claim: firstRecipient})
			firstQueued <- told{queued, err}
			<-release
			return err
		})
	}()
	first := testwait.Receive(t, "the first transaction to queue its notice", firstQueued)
	if first.err != nil || !first.queued {
		close(release)
		t.Fatalf("the first transaction queued %t: %v, want its notice queued", first.queued, first.err)
	}
	secondPID, secondEnded := make(chan int32, 1), make(chan told, 1)
	go func() {
		var second told
		second.err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
				return err
			}
			secondPID <- pid
			var err error
			second.queued, err = w.queueTaskCheckFailure(ctx, tx, key, pull, reloadFailureCheck, claim.RoleImplementer, store.SavedTaskLaunch{Claim: secondRecipient})
			return err
		})
		secondEnded <- second
	}()
	pid := testwait.Receive(t, "the second transaction to begin", secondPID)
	var second told
	ended := false
	testwait.Eventually(t, "the second transaction to wait for the first one's key, or to end", func() bool {
		select {
		case second = <-secondEnded:
			ended = true
			return true
		default:
		}
		var waiting bool
		err := pool.QueryRow(ctx, `select coalesce(wait_event_type = 'Lock', false) from pg_stat_activity where pid = $1`, pid).Scan(&waiting)
		return err == nil && waiting
	})
	close(release)
	if err := testwait.Receive(t, "the first transaction to commit", firstEnded); err != nil {
		t.Fatalf("commit the first transaction: %v", err)
	}
	if !ended {
		second = testwait.Receive(t, "the second transaction to end", secondEnded)
	}
	if second.err != nil {
		t.Fatalf("the second transaction: %v", second.err)
	}
	var notices int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`, key,
		string(record.OutboxKindRoleMessage)).Scan(&notices); err != nil {
		t.Fatalf("count the notices queued for %s: %v", key, err)
	}
	if notices != 1 || second.queued {
		t.Fatalf("two transactions that told check %s failed at %s at once queued %d notices (the second for %s queued %t), want one",
			reloadFailureCheck, reloadFailureHead, notices, secondRecipient, second.queued)
	}
}
