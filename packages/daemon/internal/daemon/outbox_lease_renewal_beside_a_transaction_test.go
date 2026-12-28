package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALaneRenewsItsRowsLeaseWhileTheRowIsInsideATransaction(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	ctx := context.Background()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, runningRoot(issue, phase.Implementing))
	client := &blockingDispatch{issue: dispatch.Issue{Key: issue, Status: "todo"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue,
		record.HandOverStatusWrite("todo", "todo", "LEGION-1", 1), clock.Now()))

	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the locking transaction: %v", err)
	}
	var unlocked sync.Once
	unlock := func() { unlocked.Do(func() { _ = lock.Rollback(context.Background()) }) }
	t.Cleanup(unlock)
	if _, err := lock.Exec(ctx, "lock table handovers in access exclusive mode"); err != nil {
		t.Fatalf("lock the hand-over table against the row's read: %v", err)
	}
	runLanes(t, runner, clock, unlock)

	awaitOneLockWaiter(t, pool, "the row's read of its hand-over to wait on the test's lock")
	id := outboxIDs(t, pool)[0]
	claimed := rowStateOf(t, pool, id)
	if claimed.leaseToken == "" || claimed.leaseUntil == nil {
		t.Fatalf("the running row is leased %q until %v, want it the lane's", claimed.leaseToken, claimed.leaseUntil)
	}

	renewEvery := outboxLease / 3
	clock.advance(renewEvery)
	if fired := clock.fire(renewEvery); fired != 1 {
		t.Fatalf("renewal timers fired = %d, want the running row's", fired)
	}
	renewed := rowStateOf(t, pool, id)
	if renewed.leaseUntil == nil || !renewed.leaseUntil.Equal(clock.Now().Add(outboxLease)) {
		t.Fatalf("lease_until = %v after the tick, want %v, a whole lease ahead of now: the tick was not served while the row held its transaction",
			renewed.leaseUntil, clock.Now().Add(outboxLease))
	}
	if renewed.leaseToken != claimed.leaseToken {
		t.Fatalf("lease token %q after the tick, want the row's own %q", renewed.leaseToken, claimed.leaseToken)
	}

	unlock()
	testwait.Eventually(t, "the row finished once the lock went", func() bool { return outboxRows(t, pool) == 0 })
}

func TestALeaseRenewalThatFindsItsRowGoneSaysWhy(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	now := time.Now().UTC()
	rows := []record.OutboxRow{
		mustOutboxRow(t, "LEGION-208", record.HandOverStatusWrite("todo", "todo", "LEGION-1", 1), now),
		mustOutboxRow(t, "LEGION-209", record.IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7,
			Role: claim.RolePlanner, CloseRoles: []claim.Role{claim.RolePlanner}}, now),
		mustOutboxRow(t, "LEGION-210", record.SuperviseRequest{Op: "end_session", Tree: "LEGION-208", Role: claim.RoleImplementer,
			Generation: 3, Reason: "the issue is done"}, now),
		mustOutboxRow(t, "LEGION-211", record.IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7,
			Launcher: true, Close: true, PodUID: "pod-a"}, now),
		mustOutboxRow(t, "LEGION-212", record.CloseRead{Generation: 1}, now),
		mustOutboxRow(t, "LEGION-212", record.CloseRead{Generation: 1}, now),
	}
	for _, row := range rows {
		enqueueOutbox(t, pool, records, row)
	}
	for i, id := range outboxIDs(t, pool) {
		rows[i].ID, rows[i].LeaseToken = id, "this-run"
	}
	status, closeCheck, endSession, launcherClose, closeRead, folder := rows[0], rows[1], rows[2], rows[3], rows[4], rows[5]
	logs, log := watchedLog()
	runner := &outbox{pool: pool, records: records, log: log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	lease := func(row record.OutboxRow, token string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update outbox set lease_token = $2, lease_until = now() + interval '5 minutes'
			where id = $1`, row.ID, token); err != nil {
			t.Fatalf("lease row %d to %s: %v", row.ID, token, err)
		}
	}
	tick := func(row record.OutboxRow) {
		runner.renewOnce(ctx, row, &leaseRenewal{warned: map[int64]bool{}}, now)
	}
	goneUnderTick := func(row record.OutboxRow, remove func(tx pgx.Tx) error) {
		t.Helper()
		lease(row, row.LeaseToken)
		holding, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("begin the transaction that deletes row %d: %v", row.ID, err)
		}
		defer func() { _ = holding.Rollback(context.Background()) }()
		if err := remove(holding); err != nil {
			t.Fatalf("delete row %d: %v", row.ID, err)
		}
		ticked := make(chan struct{})
		go func() {
			tick(row)
			close(ticked)
		}()
		awaitOneLockWaiter(t, pool, "the tick's renewal to wait on the delete's lock")
		if err := holding.Commit(ctx); err != nil {
			t.Fatalf("commit the delete of row %d: %v", row.ID, err)
		}
		select {
		case <-ticked:
		case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
			t.Fatalf("the tick over row %d did not end once the delete committed", row.ID)
		}
	}
	finish := func(row record.OutboxRow) func(pgx.Tx) error {
		return func(tx pgx.Tx) error { return records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken) }
	}
	lines := map[string]string{
		"lost":     "level=WARN msg=\"outbox row lease lost",
		"finished": "level=INFO msg=\"outbox row finished while its run goes on",
		"lapsed":   "level=WARN msg=\"outbox row gone while its run goes on: another lane finished it after this lease lapsed",
		"dropped":  "level=WARN msg=\"outbox row gone while its run goes on: a newer write of its issue may have dropped it",
		"folded":   "level=WARN msg=\"outbox row gone while its run goes on: after this lease lapsed, another read of its issue may have folded it",
	}
	want := func(when string, counts map[string]int) {
		t.Helper()
		for name, line := range lines {
			if got := count(logs, line); got != counts[name] {
				t.Errorf("%s: %s lines = %d, want %d: %s", when, name, got, counts[name], logs.String())
			}
		}
	}

	lease(status, "another-lane")
	tick(status)
	want("after a tick that found another lane's lease", map[string]int{"lost": 1})
	goneUnderTick(closeCheck, finish(closeCheck))
	want("after a tick that found the close's check finished", map[string]int{"lost": 1, "finished": 1})
	goneUnderTick(launcherClose, finish(launcherClose))
	want("after a tick that found the launcher's close check finished", map[string]int{"lost": 1, "finished": 2})
	goneUnderTick(endSession, finish(endSession))
	want("after a tick that found a session's end finished by another lane", map[string]int{"lost": 1, "finished": 2, "lapsed": 1})
	goneUnderTick(status, func(tx pgx.Tx) error { return records.DropStatusWrites(ctx, tx, status.Issue) })
	want("after a tick that found the status write dropped", map[string]int{"lost": 1, "finished": 2, "lapsed": 1, "dropped": 1})
	lease(folder, "folder")
	folder.LeaseToken = "folder"
	goneUnderTick(closeRead, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "update outbox set lease_until = now() - interval '1 second' where id = $1", closeRead.ID); err != nil {
			return err
		}
		folded, _, err := records.FoldCloseReads(ctx, tx, folder)
		if err == nil && (len(folded) != 1 || folded[0].ID != closeRead.ID) {
			err = fmt.Errorf("the fold took %+v, want row %d", folded, closeRead.ID)
		}
		return err
	})
	want("after a tick that found the read of the checks folded", map[string]int{"lost": 1, "finished": 2, "lapsed": 1, "dropped": 1, "folded": 1})
}
