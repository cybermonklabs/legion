package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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
// superseded, a row whose issue somebody moved since, a row over an acceptance the record holds,
// and a set-back's checks in their order (reassertRule.stale): its status changed after the write
// it undoes, its issue moved to a third status, and it stands over an acceptance the record holds.
// Each drop writes the line its check wrote, settles what its check settled, writes nothing to
// Dispatch and leaves its issue's lock free, since the validator takes that lock and hands its
// release to the executor only for a row it keeps. A set-back's checks judge the read made after
// the fence it may post first (fenceUnlanded), so one case posts that fence and is dropped on the
// read after it.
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
		lingerEndedTree(t, pool, records, "LEGION-208", "LEGION-209", false)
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
		lingerEndedTree(t, pool, records, "LEGION-300", "LEGION-301", true)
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

	t.Run("a set-back whose status changed after the write it undoes", func(t *testing.T) {
		t.Parallel()
		// The ancestor's events after the session's retro the set-back is over hold the person's
		// in_progress and end on the person's retro: a status change after the write the row undoes
		// (setBackStands), whose finish queues the seed the person's move to an accepted status owes
		// the step waiting on the ancestor (finishUnwritten).
		w := newSetBackWorld(t)
		w.showThrough(w.moves.personsRetro)
		row := leasedRow(t, w.rig.pool, w.setBackRow())
		logged := staleStatus(t, w.rig.runner, w.rig.pool, row, "its issue's status changed after the write it undoes",
			"outbox set-back finished without writing: the issue's status changed after the write it undoes")
		noDispatchWrite(t, &w.rig.client.outboxDispatch)
		setBackSeeded(t, w, logged, w.moves.personsRetro.seq)
	})

	t.Run("a set-back whose issue moved to a third status", func(t *testing.T) {
		t.Parallel()
		// After the session's retro the set-back is over, the daemon's own write took the ancestor
		// to todo, a change the set-back's check passes over (setBackOwed), so the row is owed its
		// write and finds the issue at a third status (statusMoved). The person's retro lands after
		// that check read the events and before the finish reads them again
		// (finishUnwrittenReading), which queues the seed it owes the step waiting on the ancestor.
		w := newSetBackWorld(t)
		retro := w.moves.sessionRetro.seq
		w.rig.client.eventLog = []json.RawMessage{markedStatusEvent(basisSeedAncestor, retro+1, "todo", "")}
		w.rig.client.issues[basisSeedAncestor] = dispatch.Issue{Key: basisSeedAncestor, Status: "todo", LastSeq: retro + 1,
			Labels: []string{dispatch.LegionLabel}, HandedOver: true}
		client := &hookedEvents{basisDispatch: w.rig.client}
		// The hook runs before the first read of the events, and sets the one that runs before the
		// second: the person's retro lands between the two.
		client.before = func() {
			client.before = func() {
				w.rig.client.eventLog = append(w.rig.client.eventLog, issueEvent(basisSeedAncestor, retro+2, "issue.updated", basisSeedPerson,
					map[string]any{"key": basisSeedAncestor, "status": "retro", "changed": []string{"status"}, "last_seq": retro + 2}))
			}
		}
		w.rig.runner.dispatch = client
		row := leasedRow(t, w.rig.pool, w.setBackRow())
		logged := staleStatus(t, w.rig.runner, w.rig.pool, row, "somebody moved its issue to another status since it was queued", "")
		noDispatchWrite(t, &w.rig.client.outboxDispatch)
		if want := []int64{retro, retro}; !slices.Equal(w.rig.client.afters, want) {
			t.Fatalf("the set-back read the events of %s after %v, want after %v: its check's read and its finish's", basisSeedAncestor, w.rig.client.afters, want)
		}
		setBackSeeded(t, w, logged, retro+2)
	})

	t.Run("a set-back over an acceptance the record holds", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "LEGION-208", Phase: phase.Retro, Generation: 1, Status: "retro", DispatchStatus: "retro"})
		// The set-back an acceptance queued before its request (the API's queueSetBack): the
		// request landed at the sequence after the one it was fenced on, the daemon's own change,
		// which the set-back's own check passes over (setBackOwed), and the acceptance's fact has
		// recorded it.
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.ReassertStatusWrite("needs_review", "retro", 9), time.Now()))
		client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "retro", LastSeq: 10},
			events: []json.RawMessage{markedStatusEvent("LEGION-208", 10, "retro", "")}}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		staleStatus(t, runner, pool, row, "the daemon records the acceptance or the close Dispatch shows",
			"outbox status write finished without writing: the daemon records the acceptance or the close Dispatch shows")
		noDispatchWrite(t, client)
		if want := []int64{9}; !slices.Equal(client.afters, want) {
			t.Fatalf("the set-back read the events of LEGION-208 after %v, want after %v: its own check first", client.afters, want)
		}
	})

	t.Run("a set-back that posts its fence and is dropped on the read after it", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: "LEGION-208", Title: "LEGION-208", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done"})
		// The set-back a close queued before its request reads Dispatch still at the sequence the
		// request is fenced on, at the status before it, so it posts its fence (fenceUnlanded). The
		// close's request lands just before the fence, and the close's fact has recorded the close.
		// Only the read after the fence shows the done the record holds (overAcceptance): the read
		// before it shows the in_progress the row carries, on which no check drops the row, so checks
		// asked before the fence would write in_progress over the close.
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.ReassertStatusWrite("in_progress", "done", 9), time.Now()))
		client := &lateLanding{outboxDispatch: &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress", LastSeq: 9}}, landed: "done"}
		runner := &outbox{pool: pool, records: records, dispatch: client, now: time.Now}
		line := "outbox status write finished without writing: the daemon records the acceptance or the close Dispatch shows"
		logged := staleStatus(t, runner, pool, row, "the daemon records the acceptance or the close Dispatch shows", line)
		if len(client.messages) != 1 || !strings.Contains(client.messages[0], "ends any chance that it lands later") {
			t.Fatalf("messages = %q, want the one fence", client.messages)
		}
		if len(client.statuses) != 0 || len(client.handOvers) != 0 {
			t.Fatalf("Dispatch took statuses %q and hand-overs %q, want none", client.statuses, client.handOvers)
		}
		if lines := textLines(logged, fmt.Sprintf("msg=%q", line)); len(lines) != 1 || !strings.Contains(lines[0], " dispatch=done ") {
			t.Fatalf("logged %q, want one line judging Dispatch's done, which only the read after the fence shows", lines)
		}
	})
}

// staleStatus runs row, a stale status row, through runner over a real lock of its issue, as a
// lane runs it (staleRun), and holds the drop to the line its check writes, once (none where line
// is empty), and to its issue's lock left free. It answers the run's log.
func staleStatus(t *testing.T, runner *outbox, pool *store.Pool, row record.OutboxRow, why, line string) string {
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
	return s.logs.String()
}

// noDispatchWrite holds client to no status write, no hand-over and no message.
func noDispatchWrite(t *testing.T, client *outboxDispatch) {
	t.Helper()
	if len(client.statuses) != 0 || len(client.handOvers) != 0 || len(client.messages) != 0 {
		t.Fatalf("Dispatch took statuses %q, hand-overs %q and messages %q, want none", client.statuses, client.handOvers, client.messages)
	}
}

// setBackSeeded holds w's set-back, dropped by its validator, to the seed its finish queued for the
// step waiting on the ancestor (finishUnwritten), and to the one line in logged that names the
// person's move at seq it queued the seed on.
func setBackSeeded(t *testing.T, w *setBackWorld, logged string, seq int64) {
	t.Helper()
	if seeds := pendingBasisSeedsOf(t, w.rig.pool, basisSeedRoot); len(seeds) != 1 || seeds[0] != basisSeedPending(1) {
		t.Fatalf("pending-basis seeds of %s after the set-back = %#v, want the one of its waiting step: %#v", basisSeedRoot, seeds, basisSeedPending(1))
	}
	line := "outbox set-back finished without writing under a person's move to an accepted status, and queued the seeds of the steps waiting on its issue"
	if lines := textLines(logged, fmt.Sprintf("msg=%q", line)); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" seq=%d ", seq)) ||
		!strings.HasSuffix(lines[0], " seeds=1") {
		t.Fatalf("logged %q, want one line naming the person's move at %d and one seed", lines, seq)
	}
}
