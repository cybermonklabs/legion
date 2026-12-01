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

// The read of when each start's wait for its pod began dates each role whose start waits by its
// row's awaits_pod_since, the moment its first try that waits ended, and by nothing else: the
// checker's row, queued at the store's now(), began to wait at first, and its second try, which
// waits too, keeps that moment; the critic's began to wait at second; and the tester's, whose last
// error reads as the same wait but whose try did not end in one, is dated by nothing, as
// StartsWaitingForPod lists it nowhere. The roles the read dates are the roles StartsWaitingForPod
// lists. The control is the read dating each wait by its row's created_at in place of its
// awaits_pod_since.
func TestStartsWaitingForPodSinceDatesEachWaitFromItsFirstTry(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		checker := queueWaitingChecker(t, records, tx, first)
		triedOnce(t, records, tx, checker, second, podWaitText, &second)
		for _, start := range []struct {
			role        claim.Role
			awaitsPodAt *time.Time
		}{{role: "critic", awaitsPodAt: &second}, {role: claim.RoleTester}} {
			id, err := records.EnqueueID(ctx, tx, podWaitStart(t, start.role, "Do the step.", second))
			must(t, err)
			triedOnce(t, records, tx, id, second, podWaitText, start.awaitsPodAt)
		}

		since, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION")
		must(t, err)
		want := map[claim.Role]time.Time{"checker": first, "critic": second}
		if len(since) != 1 || len(since[podWaitIssue]) != len(want) {
			t.Fatalf("the waits for their pod of the starts of LEGION began %v, want %s's checker at %s and critic at %s alone",
				since, podWaitIssue, first, second)
		}
		for role, at := range want {
			if got, ok := since[podWaitIssue][role]; !ok || !got.Equal(at) {
				t.Errorf("the %s's wait for its pod began %v, want %s, when its first try that waits ended", role, got, at)
			}
		}
		waiting, err := records.StartsWaitingForPod(ctx, tx, "LEGION")
		must(t, err)
		if len(waiting[podWaitIssue]) != len(since[podWaitIssue]) {
			t.Fatalf("the starts of %s that wait for their pod are %v, and the read dates %v; want the same roles", podWaitIssue, waiting[podWaitIssue], since[podWaitIssue])
		}
		for _, role := range waiting[podWaitIssue] {
			if _, dated := since[podWaitIssue][role]; !dated {
				t.Errorf("the %s's start waits for its pod, and the read dates no wait of it", role)
			}
		}
	})
}
