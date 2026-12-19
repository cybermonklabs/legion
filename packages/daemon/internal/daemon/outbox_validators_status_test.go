package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// staleStatusCases are status rows their validator (validateStatus) finds no longer owed, one for
// each check a status row asks under its issue's lock before its write: a row whose lease no
// longer holds once it has the lock, a person's handover whose label is gone, a hand-over whose
// child a person moved, a hand-over that no longer holds, a close the issue's re-admission
// superseded, a row whose issue somebody moved since, and a row over an acceptance the record
// holds. Each drop writes the line its check wrote, settles what its check settled, writes nothing
// to Dispatch and leaves its issue's lock free, since the validator takes that lock and hands its
// release to the executor only for a row it keeps. A set-back is judged by its executor on the
// read made after its fence (fenceUnlanded), so no case here is a set-back but the lease's.
func staleStatusCases(t *testing.T) {
	t.Run("a status row whose lease no longer holds once it has its issue's lock", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.ReassertStatusWrite("in_progress", "done", 9), time.Now()))
		if _, err := pool.Exec(context.Background(), "delete from outbox where id = $1", row.ID); err != nil {
			t.Fatalf("drop the set-back under its lease: %v", err)
		}
		// Dispatch fails every read, so a run that reads Dispatch at all answers that read's error.
		client := &outboxDispatch{getErr: errors.New("Dispatch is unreachable")}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "its row was dropped, or another lane leased it, while it waited on its issue's lock",
			"outbox status write finished without reading or writing Dispatch: its row was dropped, or another lane leased it, while it waited on its issue's lock")
		noDispatchWrite(t, client)
	})

	t.Run("a person's handover whose label is gone", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage"}}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "the issue no longer carries the label of the person's handover",
			"outbox: a person's handover is not written; the label is gone")
		noDispatchWrite(t, client)
	})

	t.Run("a hand-over whose child a person moved", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		lingeringTree(t, pool, records, "LEGION-208", "LEGION-209", false)
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-209", record.HandOverStatusWrite("todo", "in_progress", "LEGION-208", 1), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-209", Status: "backlog"}}
		runner := lockProbeOutbox(pool, records)
		runner.dispatch = client
		staleStatus(t, runner, pool, row, "a person moved the child, so its hand-over's fence is dropped", "")
		noDispatchWrite(t, client)
		if fence := fenceOf(t, pool, records, "LEGION-209"); fence != nil {
			t.Fatalf("LEGION-209's fence after the dropped hand-over = %+v, want it dropped with the row", fence)
		}
	})

	t.Run("a hand-over that no longer holds", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		lingeringTree(t, pool, records, "LEGION-300", "LEGION-301", true)
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-301", record.HandOverStatusWrite("todo", "in_progress", "LEGION-300", 1), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-301", Status: "in_progress"}}
		runner := lockProbeOutbox(pool, records)
		runner.dispatch = client
		staleStatus(t, runner, pool, row, "the hand-over no longer holds", "outbox hand-over no longer holds; finished without writing")
		noDispatchWrite(t, client)
		if fence := fenceOf(t, pool, records, "LEGION-301"); fence != nil {
			t.Fatalf("LEGION-301's cancelled fence after the dropped hand-over = %+v, want it dropped", fence)
		}
	})

	t.Run("a close the issue's re-admission superseded", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "LEGION-208", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress"})
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.CloseStatusWrite("done", "in_progress", "merged", 1), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "the issue was taken back into the workflow in a generation of its own",
			"outbox close finished without writing: the issue was taken back into the workflow in a generation of its own")
		noDispatchWrite(t, client)
	})

	t.Run("a status row whose issue somebody moved since", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "backlog"}}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "somebody moved its issue to another status since it was queued", "")
		noDispatchWrite(t, client)
	})

	t.Run("a status row over an acceptance the record holds", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "LEGION-208", Phase: phase.Retro, Generation: 1, Status: "retro", DispatchStatus: "retro"})
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("needs_review", "retro", ""), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "retro", LastSeq: 9}}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "the daemon records the acceptance or the close Dispatch shows",
			"outbox status write finished without writing: the daemon records the acceptance or the close Dispatch shows")
		noDispatchWrite(t, client)
	})
}

// staleStatus runs row, a stale status row, through runner over a real lock of its issue, as a
// lane runs it (staleRun), and holds the drop to the line its check writes, once (none where line
// is empty), and to its issue's lock left free.
func staleStatus(t *testing.T, runner *outbox, pool *store.Pool, row record.OutboxRow, why, line string) {
	t.Helper()
	waited := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) {
		select {
		case waited <- issue:
		default:
		}
	}}
	runner.issueLocks = locks
	var s staleRun
	s.watch(runner)
	s.run(t, runner, pool, row, why)
	if line != "" {
		if lines := textLines(s.logs.String(), fmt.Sprintf("msg=%q", line)); len(lines) != 1 {
			t.Fatalf("logged %q %d times, want once; log:\n%s", line, len(lines), s.logs.String())
		}
	}
	taken := make(chan func(), 1)
	go func() { taken <- locks.Lock(row.Issue) }()
	select {
	case unlock := <-taken:
		unlock()
	case issue := <-waited:
		t.Fatalf("the dropped row left the lock of %s held", issue)
	case <-time.After(time.Minute):
		t.Fatalf("the lock of %s was neither taken nor waited on within a minute", row.Issue)
	}
}

// noDispatchWrite holds client to no status write, no hand-over and no message.
func noDispatchWrite(t *testing.T, client *outboxDispatch) {
	t.Helper()
	if len(client.statuses) != 0 || len(client.handOvers) != 0 || len(client.messages) != 0 {
		t.Fatalf("Dispatch took statuses %q, hand-overs %q and messages %q, want none", client.statuses, client.handOvers, client.messages)
	}
}
