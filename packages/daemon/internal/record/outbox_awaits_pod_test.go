package record

import (
	"context"
	"strings"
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
	seedAt(t, tx, issueFixture(podWaitIssue), phase.Implementing)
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

// The read of the starts that wait for their pod, and of when each wait began, lists each role
// whose start waits once, in the order its row was queued, and dates it by its row's
// awaits_pod_since, the moment its first try that waits ended, and by nothing else. The critic's
// row is queued first and began to wait at second. The checker's, queued after it at the store's
// now(), began to wait at first, and its second try, which waits too, keeps that moment. The
// tester's, whose last error reads as the same wait but whose try did not end in one, is listed
// nowhere. So the critic comes before the checker, which
// is the order of their rows alone: by name and by date the checker is first. The controls are the
// read dating each wait by its row's created_at in place of its awaits_pod_since, and the read
// listing the roles from the newest row to the oldest.
func TestStartsWaitingForPodSinceDatesEachWaitFromItsFirstTry(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(podWaitIssue), phase.Implementing)
		ids := map[claim.Role]int64{}
		for _, role := range []claim.Role{"critic", "checker", claim.RoleTester} {
			id, err := records.EnqueueID(ctx, tx, podWaitStart(t, role, "Do the step.", first))
			must(t, err)
			ids[role] = id
		}
		triedOnce(t, records, tx, ids["checker"], first, podWaitText, &first)
		triedOnce(t, records, tx, ids["checker"], second, podWaitText, &second)
		triedOnce(t, records, tx, ids["critic"], second, podWaitText, &second)
		triedOnce(t, records, tx, ids[claim.RoleTester], second, podWaitText, nil)

		waiting, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION")
		must(t, err)
		want := []WaitingStart{{Role: "critic", Phase: true, Since: second}, {Role: "checker", Phase: true, Since: first}}
		got := waiting[podWaitIssue]
		if len(waiting) != 1 || len(got) != len(want) {
			t.Fatalf("the starts of LEGION that wait for their pod are %v, want those of %s alone, %v", waiting, podWaitIssue, want)
		}
		for i, start := range want {
			if got[i].Role != start.Role || !got[i].Since.Equal(start.Since) {
				t.Errorf("start %d of %s that waits for its pod is the %s's, waiting since %s; want the %s's, since %s: the order of their rows, each dated when its first try that waits ended",
					i+1, podWaitIssue, got[i].Role, got[i].Since, start.Role, start.Since)
			}
		}
	})
}

// StartsWaitingForPodSince names each waiting start by the claim its row acts on (record.SuperviseRequest.ClaimOf),
// not by the worker of the role's step, and merges the starts that resolve to one (role, claim): an
// unnamed implementer start, a start naming the implementer's own token, and a start naming a second
// agent (`implementer-2`) are two waiting starts — the implementer's own claim, from the unnamed and
// the own-named rows merged at the oldest row's place (the unnamed row, enqueued first) with the
// earliest wait, and the second agent's — even when the current open implementer run belongs to
// the second agent. The unnamed row's wait is the later of the two, so the merge takes the earlier
// date from the newer own-named row. The controls are the merge, without which the own-named row
// is a third entry; the earlier-date update, without which the merged start keeps the unnamed
// row's later wait; and the claim rule: an unnamed queued start still uses the role's own claim,
// not the second agent's claim on the current run.
func TestStartsWaitingForPodNamesEachStartByTheClaimItsRowActsOn(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	later := at.Add(time.Minute)
	second, err := claim.AgentToken("legion", podWaitIssue, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken("legion", podWaitIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		seeded := seedAt(t, tx, issueFixture(podWaitIssue), phase.Implementing)
		// The current implementer run belongs to the second agent; queued unnamed starts still
		// act on the role's own claim, independently of that run.
		open, err := records.OpenRuns(ctx, tx, []string{seeded.Key})
		must(t, err)
		current, found := runOfRole(open, seeded.Key, claim.RoleImplementer)
		if !found {
			t.Fatal("the seed holds no open implementer run")
		}
		end(t, tx, current.Ref)
		_, err = records.StartRun(ctx, tx, current.Ref.Task(),
			current.Ref.Place().TaskPlace(), runStart(current.Ref.Place(), second, at))
		must(t, err)
		unnamed, err := records.EnqueueID(ctx, tx, podWaitStart(t, claim.RoleImplementer, "Do the step.", at))
		must(t, err)
		row, err := NewOutboxRow(podWaitIssue, SuperviseRequest{Op: "start", Tree: podWaitIssue, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Task: "Do the second agent's step.", Claim: second}, at)
		must(t, err)
		named, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		ownRow, err := NewOutboxRow(podWaitIssue, SuperviseRequest{Op: "start", Tree: podWaitIssue, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Task: "Do the role's own step again.", Claim: own}, at)
		must(t, err)
		ownNamed, err := records.EnqueueID(ctx, tx, ownRow)
		must(t, err)
		triedOnce(t, records, tx, unnamed, later, podWaitText, &later)
		triedOnce(t, records, tx, named, at, podWaitText, &at)
		triedOnce(t, records, tx, ownNamed, at, podWaitText, &at)

		waiting, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION")
		must(t, err)
		want := []WaitingStart{
			{Role: claim.RoleImplementer, Token: own, Slot: claim.Agent(claim.RoleImplementer), Phase: true, Since: at},
			{Role: claim.RoleImplementer, Token: second, Slot: "implementer-2", Phase: true, Since: at},
		}
		got := waiting[podWaitIssue]
		if len(got) != len(want) {
			t.Fatalf("the starts of %s that wait for their pod are %v, want %v: one for each claim a row acts on, the unnamed and own-named rows merged", podWaitIssue, got, want)
		}
		for i, start := range want {
			if got[i].Role != start.Role || got[i].Token != start.Token || got[i].Slot != start.Slot || !got[i].Since.Equal(start.Since) {
				t.Errorf("waiting start %d of %s is %v, want %v", i+1, podWaitIssue, got[i], start)
			}
		}
	})
}

// StartsWaitingForPodSince reads whether a waiting start names a start of the issue's working copy
// at its branch (SuperviseRequest.StartAt), whose role runs `legion working-copy` as a start on a
// task's own branch does, so the daemon's walk can judge that start against a pod whose `legion`
// lacks the command. Such a start and a start of the same role and claim that names none are two
// waits, each dated by its own rows. The control is the read without `payload ? 'startAt'`: the
// next change's start reads as the plain one, merged into it, with no StartAt.
func TestStartsWaitingForPodReadsAStartAtTheIssuesBranch(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(podWaitIssue), phase.Implementing)
		plain, err := records.EnqueueID(ctx, tx, podWaitStart(t, claim.RoleImplementer, "Do the step.", first))
		must(t, err)
		row, err := NewOutboxRow(podWaitIssue, SuperviseRequest{Op: "start", Tree: podWaitIssue, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Do the next change.",
			StartAt: &StartAt{Bookmark: "legion/" + podWaitIssue, Base: "main", MergedHead: strings.Repeat("d", 40)}}, first)
		must(t, err)
		nextChange, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		triedOnce(t, records, tx, plain, first, podWaitText, &first)
		triedOnce(t, records, tx, nextChange, second, podWaitText, &second)

		waiting, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION")
		must(t, err)
		got := waiting[podWaitIssue]
		if len(got) != 2 {
			t.Fatalf("the starts of %s that wait for their pod are %+v, want two: the plain start and the next change's start at the branch", podWaitIssue, got)
		}
		for i, want := range []struct {
			startAt bool
			since   time.Time
		}{{false, first}, {true, second}} {
			if got[i].Role != claim.RoleImplementer || got[i].StartAt != want.startAt || !got[i].Since.Equal(want.since) {
				t.Errorf("waiting start %d of %s is %+v, want the implementer's with StartAt %t, waiting since %s", i+1, podWaitIssue, got[i], want.startAt, want.since)
			}
		}
	})
}
