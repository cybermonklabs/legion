package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r listedProofRig) edit(seq int64) {
	r.t.Helper()
	r.snaps.at(seq, false)
	if !r.queue.offer(r.t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1000 + seq, Revision: seq}, nil) {
		r.t.Fatalf("the issue worker took no hint of the edit of %s at %d", writeChild, seq)
	}
	testwait.Eventually(r.t, "the issue worker runs the edit", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r listedProofRig) starts() int {
	r.t.Helper()
	var n int
	if err := r.w.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		writeChild).Scan(&n); err != nil {
		r.t.Fatalf("count the start rows of %s: %v", writeChild, err)
	}
	return n
}

func listedProofComment(seq int64) json.RawMessage {
	return issueEvent(writeChild, seq, "message.created", listedProofPerson, map[string]any{"body": "a note"})
}

type listedProofGate struct {
	dispatch.Client
	event   int64
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	failed  chan struct{}
}

func (g *listedProofGate) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	first := false
	if key == writeChild && id == g.event {
		g.once.Do(func() { first = true })
	}
	if !first {
		return g.Client.IssueEvent(ctx, key, id)
	}
	close(g.reached)
	defer close(g.failed)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return nil, false, errors.New("dispatch: the read of the event timed out")
}

const (
	listedRetrySecondListing = "a second listing at 7"
	listedRetryQueueFull     = "both slots held"
	listedRetryOneSlotFree   = "one slot held"
	listedRetryRestart       = "a restart at cursor 7"
	listedProofBarrier       = "test.slot-barrier"
)

func owedListedReplay(q *taskIssueQueue, issue string) ([]int64, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var events []int64
	for _, replay := range q.retryReplays {
		if replay.listed.Issue == issue {
			for _, event := range replay.events {
				events = append(events, event.Event)
			}
		}
	}
	return events, len(q.retryReads)
}

func requireNoticeRetriedByEvent(t *testing.T, r listedProofRig, child record.Issue, arm string) {
	t.Helper()
	r.listing(5, false)
	gate := &listedProofGate{Client: r.w.dispatch, event: 1006, reached: make(chan struct{}), release: make(chan struct{}), failed: make(chan struct{})}
	r.w.dispatch = gate
	r.listOnly(7, false, writeChild)
	r.settle()
	select {
	case <-gate.reached:
	case <-time.After(30 * time.Second):
		t.Fatalf("the issue worker read no notice at 6 within 30s of the listing at 7 after readmission at 5")
	}
	moved := r.child()
	if moved.ReadmittedSeq != 5 || moved.LastDispatchSeq != 5 || moved.StoppedBy != "" || moved.Generation <= child.Generation {
		t.Fatalf("%s while its notice at 6 is read = generation %d, re-admitted at %d, cursor %d, stopped by %q; want the run the move at 5 opened, at cursor 5",
			writeChild, moved.Generation, moved.ReadmittedSeq, moved.LastDispatchSeq, moved.StoppedBy)
	}
	if arm == listedRetrySecondListing {
		r.listOnly(7, false, writeChild)
		r.settle()
		select {
		case <-gate.failed:
			t.Fatalf("the second listing of %s at 7 waited for the issue worker's read of its notice at 6", writeChild)
		default:
		}
		if got := r.child(); got.LastDispatchSeq != 5 || got.StoppedBy != "" {
			t.Fatalf("%s after the second listing at 7 = cursor %d, stopped by %q; want the cursor left at 5, before the notice at 6 the issue worker has not taken",
				writeChild, got.LastDispatchSeq, got.StoppedBy)
		}
	}
	close(gate.release)
	idle := func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	}
	testwait.Eventually(t, "the failed read of the notice at 6 owes the issue worker a retry", func() bool {
		return idle() && r.queue.owesRetry()
	})
	switch arm {
	case listedRetryQueueFull, listedRetryOneSlotFree:
		held := 2
		if arm == listedRetryOneSlotFree {
			held = 1
		}
		barrier := make(chan struct{})
		r.queue.prepare = func(ctx context.Context, _ string) error {
			select {
			case <-barrier:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		for range held {
			if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: listedProofBarrier, Event: 1007, Revision: 7}, nil) {
				t.Fatalf("the issue worker took no hint to hold one of the slots of %s", writeChild)
			}
		}
		r.queue.retry(t.Context())
		events, reads := owedListedReplay(r.queue, writeChild)
		if want := map[string][]int64{listedRetryQueueFull: {1006}, listedRetryOneSlotFree: nil}[arm]; !slices.Equal(events, want) || reads != 0 {
			t.Fatalf("%s after the retry with %d of its 2 slots held = events %v owed, %d reads owed; want events %v owed and no read from the cursor",
				writeChild, held, events, reads, want)
		}
		r.queue.mu.Lock()
		queued := 0
		if pending := r.queue.issues[writeChild]; pending != nil {
			queued = pending.count
		}
		r.queue.mu.Unlock()
		if queued != 2 {
			t.Fatalf("%s has %d queued reads after retrying with %d of its slots held, want both slots occupied", writeChild, queued, held)
		}
		close(barrier)
		testwait.Eventually(t, "the issue worker runs the hints that held its slots", idle)
	case listedRetryRestart:
		if _, err := r.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = 7 where key = $1`, writeChild); err != nil {
			t.Fatalf("persist the cursor of %s at 7: %v", writeChild, err)
		}
		r.queue.mu.Lock()
		r.queue.retryRoster, r.queue.retryReads, r.queue.retryReplays = false, nil, nil
		r.queue.mu.Unlock()
		r.snaps.at(7, false)
		under := writeRoot
		summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
			Parent: &under, LastSeq: 7}
		if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, true); err != nil {
			t.Fatalf("the boot listing of %s at 7: %v", writeChild, err)
		}
		testwait.Eventually(t, "the issue worker runs what the boot listing hands it", idle)
		if root := readIssue(t, r.w.pool, writeRoot); root == nil || root.Phase != phase.AwaitingChildren {
			t.Fatalf("the retained root before paying the owed pass = %+v, want it awaiting children", root)
		}
		r.settle()
		if root := readIssue(t, r.w.pool, writeRoot); root == nil || root.Phase != phase.Implementing {
			t.Fatalf("the retained root after paying the owed pass = %+v, want it back at implementing", root)
		}
	}
	r.queue.retry(t.Context())
	testwait.Eventually(t, "the issue worker runs the retry", idle)
	got := r.child()
	var bySeq int64
	var taken bool
	if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0),
		exists (select 1 from processed_events where source = 'dispatch' and event_id = $3)`,
		writeChild, listedProofSource, intake.DispatchEventID(1006)).Scan(&bySeq, &taken); err != nil {
		t.Fatalf("read the receipt and the fence of the notice at 6 of %s: %v", writeChild, err)
	}
	if got.StoppedBy != listedProofSource || bySeq != 9 || !taken || got.Generation != moved.Generation {
		t.Fatalf("%s after the retry = stopped by %q, receipt of %s at %d, notice at 6 taken %t, generation %d (%d after the move at 5); want the notice at 6 settled at its own event: held by %s, its receipt at 9, in the run the move at 5 opened",
			writeChild, got.StoppedBy, listedProofSource, bySeq, taken, got.Generation, moved.Generation, listedProofSource)
	}
	ends := endSessionRows(t, r.w, writeChild)
	r.notice(6)
	r.queue.retry(t.Context())
	testwait.Eventually(t, "the issue worker runs what the retry owes", idle)
	if again := r.child(); again.StoppedBy != listedProofSource || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends || r.queue.owesRetry() {
		t.Fatalf("%s after its notice at 6 again and a retry = stopped by %q, generation %d, %d end_session rows (%d before), a retry owed %t; want it as it stood",
			writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends, r.queue.owesRetry())
	}
}

func TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		notice      int64
		workerFirst bool
		failRead    bool
		retry       string
	}{
		{name: "the listing takes the edit at 7 first, the notice at 6", notice: 6},
		{name: "the issue worker takes the edit at 7 first, the notice at 6", notice: 6, workerFirst: true},
		{name: "the listing takes the edit at 7 first, the notice at 4 before the move", notice: 4},
		{name: "the first read of the notice at 6 fails, a second listing at 7 meanwhile", notice: 6, failRead: true, retry: listedRetrySecondListing},
		{name: "the first read of the notice at 6 fails, no second listing", notice: 6, failRead: true},
		{name: "the first read of the notice at 6 fails, both of the issue's slots held at the retry", notice: 6, failRead: true, retry: listedRetryQueueFull},
		{name: "the first read of the notice at 6 fails, one of the issue's slots held at the retry", notice: 6, failRead: true, retry: listedRetryOneSlotFree},
		{name: "the first read of the notice at 6 fails, a restart with the cursor persisted at 7", notice: 6, failRead: true, retry: listedRetryRestart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			log := []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofComment(4),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofComment(6),
				listedProofMove(7, listedProofPerson, "todo", false, "title"),
			}
			log[tc.notice-3] = listedProofNotice(tc.notice, 9)
			var roots []record.Issue
			if tc.failRead || tc.notice == 6 {
				roots = append(roots, liveProofRoot())
			}
			r := newListedProofRig(t, log, child, roots...)
			if !tc.failRead {
				r.w.log = slog.New(slog.NewTextHandler(os.Stderr, nil)).With("shape", tc.name)
			}
			if tc.failRead {
				requireNoticeRetriedByEvent(t, r, child, tc.retry)
				return
			}

			if tc.workerFirst {
				r.edit(7)
				applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{intake.DispatchEventID(1006)})
				if err != nil {
					t.Fatalf("read whether the issue worker took the notice at 6: %v", err)
				}
				if got := r.child(); applied[intake.DispatchEventID(1006)] || got.Generation != child.Generation || got.StoppedBy != "" {
					t.Fatalf("%s after the edit at 7 and before the listing = notice at 6 taken %t, generation %d, stopped by %q; want the closed run at generation %d and the notice left for the run the move at 5 opens",
						writeChild, applied[intake.DispatchEventID(1006)], got.Generation, got.StoppedBy, child.Generation)
				}
			}
			r.listing(7, false)
			if tc.notice > 5 {
				child := r.child()
				processed, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{intake.DispatchEventID(1006)})
				if err != nil {
					t.Fatal(err)
				}
				reads, applied := r.snaps.counts(writeChild)
				t.Logf("after listing: tree=%s parent=%v local=%s shown=%s phase=%s cursor=%d generation=%d readmission=%d hold=%s notice1006=%t reads=%d applied=%d owesRetry=%t", child.Tree, child.Parent, child.Status, child.DispatchStatus, child.Phase, child.LastDispatchSeq, child.Generation, child.ReadmittedSeq, child.StoppedBy, processed[intake.DispatchEventID(1006)], reads, applied, r.queue.owesRetry())
				testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the issue worker takes the notice at 6 the listing found after the move at 5", func() bool {
					return r.child().StoppedBy == listedProofSource
				})
				got := r.child()
				if got.ReadmittedSeq != 5 || got.Generation <= child.Generation || r.starts() != 0 {
					t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at sequence %d, %d start rows, stopped by %q; want the run the move at 5 opened, held by %s with no start",
						writeChild, got.Generation, got.ReadmittedSeq, r.starts(), got.StoppedBy, listedProofSource)
				}
				ends := endSessionRows(t, r.w, writeChild)
				r.notice(6)
				if again := r.child(); again.StoppedBy != listedProofSource || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends {
					t.Fatalf("%s after its notice at 6 again = stopped by %q, generation %d, %d end_session rows (%d before); want it as it stood",
						writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends)
				}
				return
			}
			got := r.child()
			if got.StoppedBy != "" || got.ReadmittedSeq != 5 || got.Generation <= child.Generation {
				t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at sequence %d, stopped by %q; want a new run re-admitted at the move at 5",
					writeChild, got.Generation, got.ReadmittedSeq, got.StoppedBy)
			}
			ends := endSessionRows(t, r.w, writeChild)
			r.notice(4)
			if again := r.child(); again.StoppedBy != "" || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends {
				t.Fatalf("%s after its notice at 4 = stopped by %q, generation %d, %d end_session rows (%d before); want the run the move at 5 opened left as it stood",
					writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends)
			}
		})
	}
}

func TestAListingReplayOwedAgainIsOwedOnceByIssueAndEvent(t *testing.T) {
	t.Parallel()
	q := &taskIssueQueue{work: &workflowRuntime{}}
	notice := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}
	edit := intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1008, Revision: 8, Lifecycle: true}
	other := intake.IssueHint{Issue: writeRoot, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4}
	q.deferReplay([]intake.IssueHint{notice}, intake.IssueHint{Issue: writeChild, Revision: 7, Reload: true})
	q.deferReplay([]intake.IssueHint{notice, edit}, intake.IssueHint{Issue: writeChild, Revision: 8, Reload: true})
	q.deferReplay([]intake.IssueHint{notice}, intake.IssueHint{Issue: writeChild, Revision: 7, Reload: true})
	q.deferReplay([]intake.IssueHint{other}, intake.IssueHint{Issue: writeRoot, Revision: 4, Reload: true})
	events, _ := owedListedReplay(q, writeChild)
	if len(q.retryReplays) != 2 || !slices.Equal(events, []int64{1006, 1008}) || q.retryReplays[0].listed.Revision != 8 {
		t.Fatalf("after the replay of %s from its notice at 6 was owed three times = %d replays owed, events %v of %s owed, its listing at %d; want one replay of %s, events [1006 1008], its listing at 8, and one of %s",
			writeChild, len(q.retryReplays), events, writeChild, q.retryReplays[0].listed.Revision, writeChild, writeRoot)
	}
}

func listedSessionMove(seq int64, actor dispatch.Actor, status, role string) json.RawMessage {
	payload := map[string]any{"key": writeChild, "status": status, "title": writeChild, "external_links": []any{}, "changed": []string{"status"}}
	if role != "" {
		payload["status_role"] = role
	}
	return issueEvent(writeChild, seq, "issue.updated", actor, payload)
}

// TestAListingReplaysASessionsOwnTodoOfAChildItParked: session A parks writeChild at 2, and the
// listing takes that park. The daemon misses A's todo at 3 and a backlog at 4, and a listing shows
// backlog at 4. The listing replays A's todo through the custody write the issue worker runs for it
// (record.ResumeOwnStop), so A's stop ends at 3 and the hold the listing then takes is the park at 4
// in its mover's name, as the delivered events give it. Session B's own todo at 5 resumes the child.
// A person's or the controller's backlog at 4 still holds after the same listing, and B's todo at 5
// does not clear it.
func TestAListingReplaysASessionsOwnTodoOfAChildItParked(t *testing.T) {
	t.Parallel()
	sessionA, sessionB := dispatch.Actor{Kind: "session", ID: "ses_a"}, dispatch.Actor{Kind: "session", ID: "ses_b"}
	for _, tc := range []struct {
		name    string
		parks   dispatch.Actor
		role    string
		actor   string
		resumed bool
	}{
		{name: "a second session's park and its own todo", parks: sessionB, actor: "session:ses_b", resumed: true},
		{name: "a person's park after the session's todo", parks: listedProofPerson, actor: "user:a-person"},
		{name: "the controller's park after the session's todo", parks: dispatch.Actor{Kind: "session", ID: "ses_controller"},
			role: "controller", actor: record.StopActorController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, client, _ := writeBoard(t, "backlog", 2, []json.RawMessage{listedSessionMove(2, sessionA, "backlog", "")}, nil)
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			if hold := backlogStopHoldOf(t, w.pool, writeChild); hold.by != writeChild || hold.actor != "session:ses_a" || hold.seq != 2 {
				t.Fatalf("the listing at 2 held %s by %q as %q at %d, want by itself as session:ses_a at 2", writeChild, hold.by, hold.actor, hold.seq)
			}

			// The rig's Dispatch hands out its stored log itself, which a listing may reorder in place:
			// each step stores the whole log afresh, as Dispatch answers it.
			moves := func(later ...json.RawMessage) []json.RawMessage {
				return append([]json.RawMessage{listedSessionMove(2, sessionA, "backlog", ""), listedSessionMove(3, sessionA, "todo", ""),
					listedSessionMove(4, tc.parks, "backlog", tc.role)}, later...)
			}
			client.logs[writeChild] = moves()
			client.listed[1].LastSeq = 4
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			if hold := backlogStopHoldOf(t, w.pool, writeChild); hold.by != writeChild || hold.actor != tc.actor || hold.seq != 4 {
				t.Fatalf("the listing at 4 held %s by %q as %q at %d, want by itself as %q at 4", writeChild, hold.by, hold.actor, hold.seq, tc.actor)
			}

			client.logs[writeChild] = moves(listedSessionMove(5, sessionB, "todo", ""))
			client.listed[1].LastSeq, client.listed[1].Status = 5, "todo"
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			hold, child := backlogStopHoldOf(t, w.pool, writeChild), readIssue(t, w.pool, writeChild)
			if tc.resumed {
				if hold.by != "" || child.DispatchStatus != "todo" || child.LastDispatchSeq != 5 {
					t.Fatalf("session B's todo at 5 left %s held by %q as %q at %d, at %s revision %d; want no hold, at todo revision 5",
						writeChild, hold.by, hold.actor, hold.seq, child.DispatchStatus, child.LastDispatchSeq)
				}
				return
			}
			if hold.by != writeChild || hold.actor != tc.actor || hold.seq != 4 {
				t.Fatalf("session B's todo at 5 left %s held by %q as %q at %d, want the park at 4 by %q still holding",
					writeChild, hold.by, hold.actor, hold.seq, tc.actor)
			}
		})
	}
}

// TestAListingKeepsAParkAfterASessionsMissedTodoThatALaterMoveLeaves: session A parks writeChild at
// 2, and the listing takes that park. The daemon misses A's todo at 3, a backlog at 4 and a person's
// in_progress at 5, and a listing shows in_progress at 5. The listing ends A's stop and takes the park
// at 4 in its mover's name, as the delivered events give it, and starts no work. Session B's own todo
// at 6 then resumes the child only where B made that park.
func TestAListingKeepsAParkAfterASessionsMissedTodoThatALaterMoveLeaves(t *testing.T) {
	t.Parallel()
	sessionA, sessionB := dispatch.Actor{Kind: "session", ID: "ses_a"}, dispatch.Actor{Kind: "session", ID: "ses_b"}
	for _, tc := range []struct {
		name    string
		parks   dispatch.Actor
		role    string
		actor   string
		resumed bool
	}{
		{name: "a second session's park and its own todo", parks: sessionB, actor: "session:ses_b", resumed: true},
		{name: "a person's park after the session's todo", parks: listedProofPerson, actor: "user:a-person"},
		{name: "the controller's park after the session's todo", parks: dispatch.Actor{Kind: "session", ID: "ses_controller"},
			role: "controller", actor: record.StopActorController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, client, _ := writeBoard(t, "backlog", 2, []json.RawMessage{listedSessionMove(2, sessionA, "backlog", "")}, nil)
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			moves := func(later ...json.RawMessage) []json.RawMessage {
				return append([]json.RawMessage{listedSessionMove(2, sessionA, "backlog", ""), listedSessionMove(3, sessionA, "todo", ""),
					listedSessionMove(4, tc.parks, "backlog", tc.role), listedSessionMove(5, listedProofPerson, "in_progress", "")}, later...)
			}
			client.logs[writeChild] = moves()
			client.listed[1].LastSeq, client.listed[1].Status = 5, "in_progress"
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			hold, child := backlogStopHoldOf(t, w.pool, writeChild), readIssue(t, w.pool, writeChild)
			if hold.by != writeChild || hold.actor != tc.actor || hold.seq != 4 || record.InWorkflow(*child) {
				t.Fatalf("the listing at 5 left %s held by %q as %q at %d, in workflow %t (%s/%s gen %d); want held by itself as %q at 4, out of the workflow",
					writeChild, hold.by, hold.actor, hold.seq, record.InWorkflow(*child), child.Phase, child.Status, child.Generation, tc.actor)
			}

			client.logs[writeChild] = moves(listedSessionMove(6, sessionB, "todo", ""))
			client.listed[1].LastSeq, client.listed[1].Status = 6, "todo"
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			hold, child = backlogStopHoldOf(t, w.pool, writeChild), readIssue(t, w.pool, writeChild)
			if tc.resumed {
				if hold.by != "" || child.DispatchStatus != "todo" || child.LastDispatchSeq != 6 {
					t.Fatalf("session B's todo at 6 left %s held by %q as %q at %d, at %s revision %d; want no hold, at todo revision 6",
						writeChild, hold.by, hold.actor, hold.seq, child.DispatchStatus, child.LastDispatchSeq)
				}
				return
			}
			if hold.by != writeChild || hold.actor != tc.actor || hold.seq != 4 {
				t.Fatalf("session B's todo at 6 left %s held by %q as %q at %d, want the park at 4 by %q still holding",
					writeChild, hold.by, hold.actor, hold.seq, tc.actor)
			}
		})
	}
}

// TestAListingTakesASessionsMissedOwnTodoOfAChildItParkedAtItsOwnEvent: on the native route, the
// issue worker takes a park of writeChild at 2, and the daemon misses a todo at 3 that a listing at 3
// shows. Where session A parked the child and A's own todo follows, the listing leaves that todo to
// the issue worker at its own event, whose custody write ends A's stop (record.ResumeOwnStop): the
// child re-enters the workflow at revision 3. A's todo does not clear a person's park, and session
// B's todo does not clear A's.
func TestAListingTakesASessionsMissedOwnTodoOfAChildItParkedAtItsOwnEvent(t *testing.T) {
	t.Parallel()
	sessionA, sessionB := dispatch.Actor{Kind: "session", ID: "ses_a"}, dispatch.Actor{Kind: "session", ID: "ses_b"}
	for _, tc := range []struct {
		name    string
		parks   dispatch.Actor
		todo    dispatch.Actor
		actor   string
		resumed bool
	}{
		{name: "the session's own todo", parks: sessionA, todo: sessionA, resumed: true},
		{name: "a session's todo after a person's park", parks: listedProofPerson, todo: sessionA, actor: "user:a-person"},
		{name: "another session's todo", parks: sessionA, todo: sessionB, actor: "session:ses_a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1, HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(1, listedProofPerson, "in_progress", true, "title"),
				listedProofMove(2, tc.parks, "backlog", true),
				listedProofMove(3, tc.todo, "todo", true),
			}, child, liveProofRoot())
			idle := func() bool { r.queue.mu.Lock(); defer r.queue.mu.Unlock(); return len(r.queue.issues) == 0 }
			r.snaps.mu.Lock()
			r.snaps.snapshot.Status, r.snaps.snapshot.Revision, r.snaps.snapshot.Labeled = "backlog", 2, true
			r.snaps.mu.Unlock()
			if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1002, Revision: 2, Lifecycle: true}, nil) {
				t.Fatal("the issue worker refused the park's notification")
			}
			testwait.Eventually(t, "the issue worker takes the park", idle)
			if got := r.child(); got.StoppedBy != writeChild || got.StopSeq != 2 {
				t.Fatalf("the park at 2 left %s held by %q at %d, want by itself at 2", writeChild, got.StoppedBy, got.StopSeq)
			}

			r.snaps.mu.Lock()
			r.snaps.snapshot.Status = "todo"
			r.snaps.mu.Unlock()
			r.listing(3, true)
			r.settle()
			testwait.Eventually(t, "the issue worker takes the listed todo", idle)
			got := r.child()
			if tc.resumed {
				if got.StoppedBy != "" || !record.InWorkflow(got) || got.LastDispatchSeq != 3 || got.Generation != 2 {
					t.Fatalf("the listing at 3 left %s held by %q, in workflow %t at revision %d, generation %d; want no hold, in the workflow at revision 3, generation 2",
						writeChild, got.StoppedBy, record.InWorkflow(got), got.LastDispatchSeq, got.Generation)
				}
				return
			}
			if actor := backlogStopActor(t, r.w.pool, writeChild); got.StoppedBy != writeChild || actor != tc.actor || record.InWorkflow(got) {
				t.Fatalf("the listing at 3 left %s held by %q as %q, in workflow %t; want the park at 2 by %q still holding",
					writeChild, got.StoppedBy, actor, record.InWorkflow(got), tc.actor)
			}
		})
	}
}

// TestASessionsTodoOfATreeRootItParkedClearsNoStopFromAListing: a tree root whose Dispatch issue has a
// foreign parent is bound to no task of a parent's plan, so live delivery refuses a session's resume
// of it (sessionResumesOwnStop). A listing that replays the session's todo refuses it too; the same
// todo of a child of the tree names the session.
func TestASessionsTodoOfATreeRootItParkedClearsNoStopFromAListing(t *testing.T) {
	t.Parallel()
	foreign, root := "OTHER-7", writeRoot
	todo := intake.DispatchIssue{Key: writeChild, Status: "todo", StatusChanged: true, ActorSession: "ses_a"}
	for _, tc := range []struct {
		name  string
		issue record.Issue
		mover string
	}{
		{name: "a tree root with a foreign parent", issue: record.Issue{Key: writeChild, Tree: writeChild, Parent: &foreign}},
		{name: "a child of the tree", issue: record.Issue{Key: writeChild, Tree: writeRoot, Parent: &root}, mover: "session:ses_a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.issue.StoppedBy, tc.issue.StopSeq = writeChild, 2
			if got := sessionTodoActor(tc.issue, todo, 3); got != tc.mover {
				t.Fatalf("the session's todo at 3 of %s held by itself at 2 names %q, want %q", tc.name, got, tc.mover)
			}
		})
	}
}
