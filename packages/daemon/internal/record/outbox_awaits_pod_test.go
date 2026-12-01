package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// podWaitIssue is the issue these tests queue their starts on, and podWaitText the last error the
// outbox writes for its checker's start that waits for the issue's pod (the outbox's
// roleWaitsForItsPod): the text people read, which no reader decides on.
const (
	podWaitIssue = "LEGION-208"
	podWaitText  = pods.StartWaitsForPodPrefix + "checker of LEGION-208, in the pod pod-1: the pod was built before the deployment defined checker"
)

// podWaitStart is a phase start of role on podWaitIssue carrying task, due at nextAt, as
// workflow.StartOrOwe writes one.
func podWaitStart(t *testing.T, role claim.Role, task string, nextAt time.Time) OutboxRow {
	t.Helper()
	row, err := NewOutboxRow(podWaitIssue, SuperviseRequest{Op: "start", Tree: podWaitIssue, Role: role, Phase: phase.Implementing,
		Generation: 1, Task: task}, nextAt)
	if err != nil {
		t.Fatalf("build the start of %s: %v", role, err)
	}
	return row
}

// triedOnce leases row id at at and returns it to the outbox through RetryOutbox, due again at at,
// with lastErr as its last error and awaitsPodAt as the moment of a wait for the pod (nil for a
// try that ended another way), as the outbox's retry does.
func triedOnce(t *testing.T, records *Postgres, tx pgx.Tx, id int64, at time.Time, lastErr string, awaitsPodAt *time.Time) {
	t.Helper()
	leased, ok, err := records.ClaimRow(context.Background(), tx, id, at, time.Minute)
	must(t, err)
	if !ok {
		t.Fatalf("outbox row %d was not claimable at %s", id, at)
	}
	must(t, records.RetryOutbox(context.Background(), tx, id, leased.LeaseToken, at, lastErr, awaitsPodAt))
}

// awaitsPodSince is row id's awaits_pod_since, nil where it is null.
func awaitsPodSince(t *testing.T, tx pgx.Tx, id int64) *time.Time {
	t.Helper()
	var since *time.Time
	if err := tx.QueryRow(context.Background(), `select awaits_pod_since from outbox where id = $1`, id).Scan(&since); err != nil {
		t.Fatalf("read the wait of outbox row %d: %v", id, err)
	}
	return since
}

// queueWaitingChecker queues the checker's start on podWaitIssue and tries it once, the try
// ending in a wait for the pod at at, and returns its row.
func queueWaitingChecker(t *testing.T, records *Postgres, tx pgx.Tx, at time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	must(t, records.PutIssue(ctx, tx, issueFixture(podWaitIssue)))
	id, err := records.EnqueueID(ctx, tx, podWaitStart(t, "checker", "Check the change.", at))
	must(t, err)
	triedOnce(t, records, tx, id, at, podWaitText, &at)
	if since := awaitsPodSince(t, tx, id); since == nil || !since.Equal(at) {
		t.Fatalf("the checker's start that waits for its pod records its wait from %v, want %s", since, at)
	}
	return id
}

// The column's write. A try that ends in a wait for the issue's pod records the moment of its
// first such end in the row's awaits_pod_since, in the statement that writes its last error; a
// later wait of the same row keeps that first moment, so the wait is dated from when it began; a
// try that ends with any other error clears it; and the write that frees a row an enqueue queued
// again while a run held it, which resets its attempts and its last error, clears it too. The
// control is RetryOutbox leaving the column as it stands on a try that ended another way.
func TestRetryOutboxRecordsAWaitForThePodInItsOwnColumn(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	want := func(t *testing.T, tx pgx.Tx, id int64, what string, at *time.Time) {
		t.Helper()
		since := awaitsPodSince(t, tx, id)
		if (since == nil) != (at == nil) || (since != nil && !since.Equal(*at)) {
			t.Fatalf("%s: the row's wait for its pod is from %v, want %v", what, since, at)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		id := queueWaitingChecker(t, records, tx, first)

		second := first.Add(time.Minute)
		triedOnce(t, records, tx, id, second, podWaitText, &second)
		want(t, tx, id, "a second try that waits for the pod", &first)

		third := second.Add(time.Minute)
		triedOnce(t, records, tx, id, third, "Dispatch is down", nil)
		want(t, tx, id, "a try that ends in another error", nil)

		fourth := third.Add(time.Minute)
		triedOnce(t, records, tx, id, fourth, podWaitText, &fourth)
		want(t, tx, id, "a try that waits for the pod again", &fourth)

		leased, ok, err := records.ClaimRow(ctx, tx, id, fourth.Add(time.Minute), time.Minute)
		must(t, err)
		if !ok {
			t.Fatalf("outbox row %d was not claimable for its fifth run", id)
		}
		if _, err := tx.Exec(ctx, `update outbox set lease_token = lease_token || $2 where id = $1`, id, queuedAgainMark); err != nil {
			t.Fatalf("queue the row again while its run holds it: %v", err)
		}
		must(t, records.FinishOutbox(ctx, tx, id, leased.LeaseToken))
		var attempts int
		var lastError string
		if err := tx.QueryRow(ctx, `select attempts, last_error from outbox where id = $1`, id).Scan(&attempts, &lastError); err != nil {
			t.Fatalf("read the row its run freed: %v", err)
		}
		if attempts != 0 || lastError != "" {
			t.Fatalf("the row its run freed holds %d attempts and last error %q, want the reset write's none", attempts, lastError)
		}
		want(t, tx, id, "the reset write of a row queued again", nil)
	})
}

// EnqueueStart with the column. A start that takes the place of a row whose start waits for its
// pod copies nothing of that wait to the row it writes, whichever role it starts: the wait was the
// replaced start's try's, and whether the new start waits is its own next try's to record. The
// control is EnqueueStart copying the column.
func TestEnqueueStartCopiesNoWaitForThePodToTheRowItWrites(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		next claim.Role
	}{
		{name: "a start of another role", next: claim.RoleImplementer},
		{name: "a start of the same role", next: "checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			records := NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				queueWaitingChecker(t, records, tx, at)
				must(t, records.EnqueueStart(ctx, tx, podWaitStart(t, tc.next, "Do the next step.", at)))
				var id int64
				var role string
				if err := tx.QueryRow(ctx, `select id, payload->>'role' from outbox where issue = $1 and kind = 'supervise'`,
					podWaitIssue).Scan(&id, &role); err != nil {
					t.Fatalf("read the one start of %s: %v", podWaitIssue, err)
				}
				if role != string(tc.next) {
					t.Fatalf("the start of %s left is of %q, want of %q", podWaitIssue, role, tc.next)
				}
				if since := awaitsPodSince(t, tx, id); since != nil {
					t.Fatalf("the start of %s that EnqueueStart wrote waits for its pod from %s, want no wait", tc.next, since)
				}
			})
		})
	}
}
