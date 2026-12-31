package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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

func (r listedProofRig) taken(seq int64) bool {
	r.t.Helper()
	var taken bool
	if err := r.w.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(1000+seq)).Scan(&taken); err != nil {
		r.t.Fatalf("read whether the issue worker took the event at %d of %s: %v", seq, writeChild, err)
	}
	return taken
}

func (r listedProofRig) receipt() int64 {
	r.t.Helper()
	var bySeq int64
	if err := r.w.pool.QueryRow(context.Background(), `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0)`,
		writeChild, listedProofSource).Scan(&bySeq); err != nil {
		r.t.Fatalf("read the receipt of the stop of %s on %s: %v", listedProofSource, writeChild, err)
	}
	return bySeq
}

func (r listedProofRig) mirrorBlocker(blocker string) {
	r.t.Helper()
	if _, err := r.w.pool.Exec(context.Background(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
		values ($1, 'CAPTURE', 'done', array[$2::text], 3, $3), ($2, 'CAPTURE', 'todo', '{}', 9, null)
		on conflict (key) do update set status = excluded.status, blockers = excluded.blockers, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
		writeChild, blocker, writeRoot); err != nil {
		r.t.Fatalf("mirror %s at done, blocked by %s at todo: %v", writeChild, blocker, err)
	}
}

func (r listedProofRig) mirrored() string {
	r.t.Helper()
	var status string
	if err := r.w.pool.QueryRow(context.Background(), `select coalesce((select status from dispatch_issues where key = $1), '')`, writeChild).Scan(&status); err != nil {
		r.t.Fatalf("read the mirrored status of %s: %v", writeChild, err)
	}
	return status
}

type listedProofHistory struct {
	dispatch.Client
	mu     sync.Mutex
	calls  int
	during func()
	pages  []func(dispatch.EventPage) (dispatch.EventPage, error)
}

func (h *listedProofHistory) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := h.Client.EventsPage(ctx, key, after)
	if key != writeChild || err != nil {
		return page, err
	}
	h.mu.Lock()
	call := h.calls
	h.calls++
	h.mu.Unlock()
	if call == 0 && h.during != nil {
		h.during()
	}
	if call < len(h.pages) {
		return h.pages[call](page)
	}
	return page, nil
}

func listedProofPage(page dispatch.EventPage, keep func(int64) bool) (dispatch.EventPage, error) {
	kept := dispatch.EventPage{Last: page.Last, More: page.More}
	for _, raw := range page.Events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, err
		}
		if keep(head.Seq) {
			kept.Events = append(kept.Events, raw)
		}
	}
	return kept, nil
}

func listedProofWithout(seq int64) func(dispatch.EventPage) (dispatch.EventPage, error) {
	return func(page dispatch.EventPage) (dispatch.EventPage, error) {
		return listedProofPage(page, func(at int64) bool { return at != seq })
	}
}

func listedProofThrough(seq int64, more bool) func(dispatch.EventPage) (dispatch.EventPage, error) {
	return func(page dispatch.EventPage) (dispatch.EventPage, error) {
		kept, err := listedProofPage(page, func(at int64) bool { return at <= seq })
		kept.Last, kept.More = seq, more
		return kept, err
	}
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
	if moved.StoppedBy != listedProofSource || moved.StopSeq != 6 || moved.Generation != child.Generation+1 || moved.ReadmittedSeq != 5 ||
		moved.LastDispatchSeq != 5 || r.starts() != 0 || !r.taken(6) || r.receipt() != 9 {
		t.Fatalf("%s while its notice at 6 is read = stopped by %q at %d, generation %d, re-admitted at %d, cursor %d, %d start rows, notice at 6 taken %t, receipt of %s at %d; "+
			"want the run the move at 5 opened (generation %d) held by %s at its notice at 6, taken from the history the issue worker read after that move, with the receipt at 9, the cursor at 5 and no start",
			writeChild, moved.StoppedBy, moved.StopSeq, moved.Generation, moved.ReadmittedSeq, moved.LastDispatchSeq, r.starts(), r.taken(6), listedProofSource, r.receipt(),
			child.Generation+1, listedProofSource)
	}
	if arm == listedRetrySecondListing {
		r.listOnly(7, false, writeChild)
		r.settle()
		select {
		case <-gate.failed:
			t.Fatalf("the second listing of %s at 7 waited for the issue worker's read of its notice at 6", writeChild)
		default:
		}
		if got := r.child(); got.LastDispatchSeq != 5 || got.StoppedBy != listedProofSource || got.StopSeq != 6 || got.Generation != moved.Generation ||
			r.starts() != 0 || !r.taken(6) || r.receipt() != 9 {
			t.Fatalf("%s after the second listing at 7 = cursor %d, stopped by %q at %d, generation %d (%d while the notice is read), %d start rows, notice at 6 taken %t, receipt %d; "+
				"want it as it stood while the notice is read: the cursor left at 5, held by %s at 6 in the same run, no start, the receipt at 9",
				writeChild, got.LastDispatchSeq, got.StoppedBy, got.StopSeq, got.Generation, moved.Generation, r.starts(), r.taken(6), r.receipt(), listedProofSource)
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
	bySeq, taken := r.receipt(), r.taken(6)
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
			if tc.failRead {
				roots = append(roots, liveProofRoot())
			}
			r := newListedProofRig(t, log, child, roots...)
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

func listedProofDone() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func listedProofMoveThenNotice() []json.RawMessage {
	return []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		listedProofComment(4),
		listedProofMove(5, listedProofPerson, "todo", false),
		listedProofNotice(6, 9),
		listedProofMove(7, listedProofPerson, "todo", false, "title"),
	}
}

func TestAStopNoticeToADoneIssueWaitsOnlyForAMoveItsRecordHasNotTaken(t *testing.T) {
	t.Parallel()
	done := listedProofDone()
	waited := func(t *testing.T, r listedProofRig, seq int64) {
		t.Helper()
		r.notice(seq)
		if got := r.child(); got.StoppedBy != "" || got.Generation != done.Generation || r.taken(seq) || r.queue.owesRetry() {
			t.Fatalf("%s after its notice at %d while its record holds it done at 3 = stopped by %q, generation %d, notice taken %t, a retry owed %t; want the notice left untaken for the move its record has not taken, and nothing owed",
				writeChild, seq, got.StoppedBy, got.Generation, r.taken(seq), r.queue.owesRetry())
		}
	}

	t.Run("the issue stays done", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, []json.RawMessage{
			listedProofMove(3, listedProofPerson, record.DoneStatus, false),
			listedProofComment(4),
			listedProofNotice(5, 9),
		}, done)
		r.notice(5)
		if got := r.child(); got.StoppedBy != "" || got.Generation != done.Generation || !r.taken(5) || r.queue.owesRetry() || r.starts() != 0 {
			t.Fatalf("%s after its notice at 5 with no move away from done = stopped by %q, generation %d, notice taken %t, a retry owed %t, %d start rows; want the notice settled once on the done issue: no hold, no retry, no start",
				writeChild, got.StoppedBy, got.Generation, r.taken(5), r.queue.owesRetry(), r.starts())
		}
	})

	idle := func(r listedProofRig) func() bool {
		return func() bool {
			r.queue.mu.Lock()
			defer r.queue.mu.Unlock()
			return len(r.queue.issues) == 0
		}
	}
	held := func(t *testing.T, r listedProofRig, after string, generation uint64, noStart bool) {
		t.Helper()
		got := r.child()
		if got.StoppedBy != listedProofSource || got.StopSeq != 6 || got.Generation != generation || got.ReadmittedSeq != 5 ||
			r.receipt() != 9 || !r.taken(6) || noStart && r.starts() != 0 {
			t.Fatalf("%s after %s = stopped by %q at %d, generation %d, re-admitted at %d, cursor %d, %d start rows, receipt of %s at %d, notice at 6 taken %t; "+
				"want the run the move at 5 opened (generation %d) held by %s at its notice at 6, its receipt at 9 (no start: %t)",
				writeChild, after, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, r.starts(), listedProofSource,
				r.receipt(), r.taken(6), generation, listedProofSource, noStart)
		}
	}

	t.Run("a listing takes the move at 5 after the notice at 6 waited, and with it the notice", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		waited(t, r, 6)
		r.listing(5, false)
		held(t, r, "the listing at 5", done.Generation+1, false)
		r.listing(7, false)
		held(t, r, "the listing at 7", done.Generation+1, false)
	})

	t.Run("the issue's own mirror row shows it done, not a blocker's that sorts first", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		r.mirrorBlocker("CAPTURE-866")
		waited(t, r, 6)
	})

	t.Run("a restart's listing at 7 takes the move at 5, then the notice at 6 that waited", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		waited(t, r, 6)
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
		r.settle()
		testwait.Eventually(t, "the issue worker runs what the boot listing hands it", idle(r))
		held(t, r, "the boot listing at 7", done.Generation+1, true)
	})

	t.Run("a session's move out of done, then a person's todo", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, []json.RawMessage{
			listedProofMove(3, listedProofPerson, record.DoneStatus, false),
			listedProofComment(4),
			listedProofMove(5, dispatch.Actor{Kind: "session", ID: "a-session"}, "in_progress", false),
			listedProofNotice(6, 9),
			listedProofMove(7, listedProofPerson, "todo", false),
		}, done)
		waited(t, r, 6)
		r.listing(7, false)
		moved := r.child()
		if moved.StoppedBy != "" || moved.ReadmittedSeq != 7 || moved.Generation <= done.Generation {
			t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at %d, stopped by %q; want the run the person's todo at 7 opened, not held",
				writeChild, moved.Generation, moved.ReadmittedSeq, moved.StoppedBy)
		}
		ends := endSessionRows(t, r.w, writeChild)
		r.notice(6)
		if got := r.child(); got.StoppedBy != "" || got.Generation != moved.Generation || endSessionRows(t, r.w, writeChild) != ends || !r.taken(6) || r.queue.owesRetry() {
			t.Fatalf("%s after its notice at 6 again = stopped by %q, generation %d (%d after the todo at 7), %d end_session rows (%d before), notice taken %t, a retry owed %t; want the notice outdated by the todo at 7, the run left as it stood",
				writeChild, got.StoppedBy, got.Generation, moved.Generation, endSessionRows(t, r.w, writeChild), ends, r.taken(6), r.queue.owesRetry())
		}
	})

	t.Run("the record takes a done observation at 4 while the notice at 6 reads its history", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		r.w.dispatch = &listedProofHistory{Client: r.w.dispatch, during: func() {
			if _, err := r.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = 4 where key = $1`, writeChild); err != nil {
				t.Errorf("commit the done observation of %s at 4: %v", writeChild, err)
			}
		}}
		waited(t, r, 6)
		if got := r.child(); got.LastDispatchSeq != 4 {
			t.Fatalf("%s after its notice at 6 = cursor %d; want the done observation at 4 taken while the notice read its history", writeChild, got.LastDispatchSeq)
		}
		r.listing(5, false)
		r.listing(7, false)
		held(t, r, "the listings at 5 and 7", done.Generation+1, false)
	})

	t.Run("a listing at 5 re-admits it while the notice at 6 reads its history", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		r.w.dispatch = &listedProofHistory{Client: r.w.dispatch, during: func() { r.listing(5, false) }}
		r.notice(6)
		held(t, r, "its notice at 6", done.Generation+1, false)
	})

	t.Run("a listing mirrors the move at 5 while the notice at 6 reads its history", func(t *testing.T) {
		t.Parallel()
		r := newListedProofRig(t, listedProofMoveThenNotice(), done)
		r.w.dispatch = &listedProofHistory{Client: r.w.dispatch, during: func() { r.listOnly(5, false, writeChild) }}
		r.notice(6)
		if got := r.child(); r.mirrored() != "todo" || got.StoppedBy != listedProofSource || got.StopSeq != 6 || got.Generation != done.Generation ||
			got.LastDispatchSeq != done.LastDispatchSeq || got.ReadmittedSeq != 0 || r.starts() != 0 || r.receipt() != 9 || !r.taken(6) {
			t.Fatalf("%s after its notice at 6 = mirrored at %q, stopped by %q at %d, generation %d, cursor %d, re-admitted at %d, %d start rows, receipt %d, notice at 6 taken %t; "+
				"want the mirror at todo and generation %d held by %s at its notice at 6 at once, at cursor %d, with no readmission and no start",
				writeChild, r.mirrored(), got.StoppedBy, got.StopSeq, got.Generation, got.LastDispatchSeq, got.ReadmittedSeq, r.starts(), r.receipt(), r.taken(6),
				done.Generation, listedProofSource, done.LastDispatchSeq)
		}
	})

	t.Run("its queued tree joins a live tree while the notice at 6 reads its history", func(t *testing.T) {
		t.Parallel()
		queued := record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Admitted, Generation: 1,
			Status: "todo", DispatchStatus: "todo", Rank: "A", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		live := liveProofRoot()
		live.Key, live.Tree, live.Title = "CAPTURE-900", "CAPTURE-900", "CAPTURE-900"
		r := newListedProofRig(t, listedProofMoveThenNotice(), done, queued, live)
		r.w.dispatch = &listedProofHistory{Client: r.w.dispatch, during: func() {
			if err := store.TransactScoped(t.Context(), r.w.pool, "adopt the queued tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				ctx = r.w.engine.OpenFact(ctx)
				if err := r.w.engine.Adopt(ctx, tx, queued, live, intake.AdoptedChild{Issue: queued.Key, Parent: live.Key}); err != nil {
					return err
				}
				return r.w.engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Errorf("adopt the tree of %s into %s: %v", writeRoot, live.Key, err)
			}
		}}
		r.notice(6)
		if got := r.child(); got.Tree != live.Tree || got.Generation != done.Generation+1 || got.LastDispatchSeq != done.LastDispatchSeq || got.StoppedBy != "" || r.taken(6) {
			t.Fatalf("%s after its notice at 6 = tree %s, generation %d, cursor %d, stopped by %q, notice taken %t; want it moved into %s at generation %d, still done at cursor %d, its notice at 6 left untaken for the move at 5",
				writeChild, got.Tree, got.Generation, got.LastDispatchSeq, got.StoppedBy, r.taken(6), live.Tree, done.Generation+1, done.LastDispatchSeq)
		}
	})

	failedPage := func(dispatch.EventPage) (dispatch.EventPage, error) {
		return dispatch.EventPage{}, errors.New("dispatch: the read of the page timed out")
	}
	for _, tc := range []struct {
		name  string
		pages []func(dispatch.EventPage) (dispatch.EventPage, error)
		fails bool
	}{
		{name: "the history before the notice has a gap at the move", pages: []func(dispatch.EventPage) (dispatch.EventPage, error){listedProofWithout(5)}, fails: true},
		{name: "a short page of the history ends before the move", pages: []func(dispatch.EventPage) (dispatch.EventPage, error){listedProofThrough(4, false)}, fails: true},
		{name: "a full page of the history reaches the move, and the page after it fails",
			pages: []func(dispatch.EventPage) (dispatch.EventPage, error){listedProofThrough(5, true), failedPage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedProofRig(t, listedProofMoveThenNotice(), done)
			r.w.dispatch = &listedProofHistory{Client: r.w.dispatch, pages: tc.pages}
			err := r.queue.applyStopReached(t.Context(), intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}, r.queue.work.dispatch.IssueEvent)
			unavailable := "Dispatch history of " + writeChild + " is unavailable at revision 5"
			if got := r.child(); (err != nil) != tc.fails || err != nil && !strings.Contains(err.Error(), unavailable) || got.StoppedBy != "" || got.Generation != done.Generation || r.taken(6) {
				t.Fatalf("%s after its notice at 6 = error %v, stopped by %q, generation %d, notice taken %t; want the notice left untaken (an error %q: %t)",
					writeChild, err, got.StoppedBy, got.Generation, r.taken(6), unavailable, tc.fails)
			}
			if tc.fails {
				waited(t, r, 6)
			}
		})
	}
}

func TestAStopNoticeToADoneIssueRaisesAHoldThatCommitsBeforeItDecides(t *testing.T) {
	done := listedProofDone()
	for _, tc := range []struct {
		name   string
		holder string
		at     int64
	}{
		{name: "the stop of CAPTURE-850 at 2", holder: "CAPTURE-850", at: 2},
		{name: "the walk's mark of the notice's own stop, its event not known", holder: listedProofSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newListedProofRig(t, listedProofMoveThenNotice(), done)
			hold := sync.OnceFunc(func() {
				if err := store.TransactScoped(t.Context(), r.w.pool, "hold "+writeChild, treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
					if err := store.LockAdmission(ctx, tx); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `update issues set stopped_by = $2, stop_seq = $3 where key = $1`, writeChild, tc.holder, tc.at)
					return err
				}); err != nil {
					t.Errorf("hold %s by %s at %d: %v", writeChild, tc.holder, tc.at, err)
				}
			})
			var transacted atomic.Bool
			t.Cleanup(intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, source, id string, _ intake.Fact) error {
				if source == "dispatch" && id == intake.DispatchEventID(1006) {
					transacted.Store(true)
					hold()
				}
				return nil
			}}))
			r.notice(6)
			hold()
			r.listing(5, false)
			if got := r.child(); got.StoppedBy != tc.holder || got.StopSeq != 6 || got.Generation != done.Generation || !r.taken(6) || r.starts() != 0 {
				t.Fatalf("%s after a hold by %s at %d that committed after its notice at 6 read its history (before the notice's apply transaction: %t), then the todo at 5 = stopped by %q at %d, generation %d, notice at 6 taken %t, %d start rows; "+
					"want the hold raised to the notice at 6, so the todo at 5 leaves it at generation %d, with no start",
					writeChild, tc.holder, tc.at, transacted.Load(), got.StoppedBy, got.StopSeq, got.Generation, r.taken(6), r.starts(), done.Generation)
			}
		})
	}
}

func TestAStopNoticeThatWaitedIsTakenOnceAParkPassesTheMoveItWaitedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		park   string
		notice bool
	}{
		{name: "a listing at 7 shows the park", park: "listing"},
		{name: "the issue worker takes the park at 7", park: "worker"},
		{name: "the issue worker takes the notice at 6 while Dispatch shows the park at 7", notice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			done := listedProofDone()
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofComment(4),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofNotice(6, 9),
				listedProofMove(7, listedProofPerson, "backlog", false),
			}, done)
			if !tc.notice {
				r.notice(6)
				if got := r.child(); got.StoppedBy != "" || got.LastDispatchSeq != 3 || r.taken(6) {
					t.Fatalf("%s after its notice at 6 = stopped by %q, cursor %d, notice taken %t; want the notice left untaken for the move at 5 its record has not taken",
						writeChild, got.StoppedBy, got.LastDispatchSeq, r.taken(6))
				}
			}
			r.snaps.mu.Lock()
			r.snaps.snapshot.Revision, r.snaps.snapshot.Status = 7, "backlog"
			r.snaps.mu.Unlock()
			switch {
			case tc.notice:
				if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}, nil) {
					t.Fatalf("the issue worker took no hint of the notice of %s at 6", writeChild)
				}
			case tc.park == "worker":
				if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1007, Revision: 7, Lifecycle: true}, nil) {
					t.Fatalf("the issue worker took no hint of the park of %s at 7", writeChild)
				}
			default:
				under := writeRoot
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "backlog", Rank: "B",
					Parent: &under, LastSeq: 7}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing of %s at 7: %v", writeChild, err)
				}
				r.settle()
			}
			testwait.Eventually(t, "the issue worker runs what the park at 7 hands it", func() bool {
				r.queue.mu.Lock()
				defer r.queue.mu.Unlock()
				return len(r.queue.issues) == 0
			})
			got := r.child()
			if !r.taken(6) || r.receipt() != 9 {
				t.Fatalf("%s after the park at 7 = cursor %d, status %s, phase %s, Dispatch status %s, stopped by %q at %d, generation %d, re-admitted at %d, notice at 6 taken %t, receipt of %s at %d, a retry owed %t; "+
					"want the notice at 6 taken at its own event, with its receipt at 9, once the record moved past the move at 5 it waited for",
					writeChild, got.LastDispatchSeq, got.Status, got.Phase, got.DispatchStatus, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq,
					r.taken(6), listedProofSource, r.receipt(), r.queue.owesRetry())
			}
		})
	}
}

func TestAStopNoticeWhoseRetryFailsAfterThePark(t *testing.T) {
	for _, tc := range []struct {
		name string
		park string
	}{
		{name: "a listing at 7 shows the park", park: "listing"},
		{name: "the issue worker takes the park at 7, and its hint comes again", park: "worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := listedProofDone()
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofComment(4),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofNotice(6, 9),
				listedProofMove(7, listedProofPerson, "backlog", false),
			}, done)
			r.notice(6)
			if got := r.child(); got.StoppedBy != "" || got.LastDispatchSeq != 3 || r.taken(6) {
				t.Fatalf("%s after its notice at 6 = stopped by %q, cursor %d, notice taken %t; want the notice left untaken for the move at 5 its record has not taken",
					writeChild, got.StoppedBy, got.LastDispatchSeq, r.taken(6))
			}
			var failed atomic.Int32
			t.Cleanup(intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(ctx context.Context, source, id string, _ intake.Fact) error {
				if source != "dispatch" || id != intake.DispatchEventID(1006) || failed.Load() >= 2 {
					return nil
				}
				var cursor int64
				if err := r.w.pool.QueryRow(ctx, `select last_dispatch_seq from issues where key = $1`, writeChild).Scan(&cursor); err != nil || cursor < 7 {
					return nil
				}
				failed.Add(1)
				return errors.New("the transaction of the notice at 6 failed after the park at 7 committed")
			}}))
			r.snaps.mu.Lock()
			r.snaps.snapshot.Revision, r.snaps.snapshot.Status = 7, "backlog"
			r.snaps.mu.Unlock()
			park := func() {
				if tc.park == "worker" {
					if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1007, Revision: 7, Lifecycle: true}, nil) {
						t.Fatalf("the issue worker took no hint of the park of %s at 7", writeChild)
					}
					return
				}
				under := writeRoot
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "backlog", Rank: "B",
					Parent: &under, LastSeq: 7}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing of %s at 7: %v", writeChild, err)
				}
				r.settle()
			}
			drained := func(what string) {
				testwait.Eventually(t, what, func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			park()
			drained("the issue worker runs what the park at 7 hands it")
			if got := r.child(); failed.Load() != 2 || got.LastDispatchSeq != 7 || r.taken(6) || !r.queue.owesRetry() {
				t.Fatalf("%s after the park at 7 = cursor %d, notice at 6 taken %t, its transaction failed %d times, a retry owed %t; "+
					"want the park taken at cursor 7, the notice at 6 tried after it in the same read and in the read its cursor owes, both failed, and a retry owed",
					writeChild, got.LastDispatchSeq, r.taken(6), failed.Load(), r.queue.owesRetry())
			}
			if tc.park == "worker" {
				park()
				drained("the issue worker runs the park at 7 again")
				if !r.taken(6) || r.receipt() != 9 {
					t.Fatalf("%s after the park at 7 again = notice at 6 taken %t, receipt of %s at %d; want the read of the hint that came again to take the notice that still waits, with its receipt at 9",
						writeChild, r.taken(6), listedProofSource, r.receipt())
				}
			}
			r.queue.retry(t.Context())
			drained("the issue worker runs the paced retry")
			got := r.child()
			if !r.taken(6) || r.receipt() != 9 {
				t.Fatalf("%s after the paced retry = cursor %d, status %s, Dispatch status %s, stopped by %q at %d, generation %d, notice at 6 taken %t, receipt of %s at %d, a retry owed %t; "+
					"want the notice at 6 taken at its own event, with its receipt at 9, though its retry failed after the park at 7 passed the move at 5",
					writeChild, got.LastDispatchSeq, got.Status, got.DispatchStatus, got.StoppedBy, got.StopSeq, got.Generation,
					r.taken(6), listedProofSource, r.receipt(), r.queue.owesRetry())
			}
		})
	}
}

func TestAStopFromAReadThatPassesAWaitingNoticeTakesTheNotice(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"a listing at 7", "the issue worker's read at 7"} {
		t.Run(read+" takes the label removal from the current facts", func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			running := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
				Generation: 2, NextChange: 2, NextChanges: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true,
				LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			r := newListedProofRig(t, []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, true),
				listedProofMove(4, listedProofPerson, "in_progress", true),
				listedProofNotice(5, 9),
				listedProofMove(6, listedProofPerson, record.DoneStatus, false, "status", "labels"),
				listedProofMove(7, listedProofPerson, "in_progress", false),
			}, running)
			if _, err := r.w.pool.Exec(t.Context(), `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
				values ($1, 'CAPTURE', 'done', '{}', 3, $2)
				on conflict (key) do update set status = excluded.status, blockers = excluded.blockers, dispatch_seq = excluded.dispatch_seq, parent = excluded.parent`,
				writeChild, writeRoot); err != nil {
				t.Fatalf("mirror %s at done at 3: %v", writeChild, err)
			}
			r.notice(5)
			if got := r.child(); got.StoppedBy != "" || got.LastDispatchSeq != 2 || r.taken(5) {
				t.Fatalf("%s after its notice at 5 while its mirror shows it done at 3 = stopped by %q, cursor %d, notice taken %t; want the notice left untaken for the move at 4 its record has not taken",
					writeChild, got.StoppedBy, got.LastDispatchSeq, r.taken(5))
			}
			r.snaps.mu.Lock()
			r.snaps.snapshot.Revision, r.snaps.snapshot.Status, r.snaps.snapshot.Labeled = 7, "in_progress", false
			r.snaps.mu.Unlock()
			under := writeRoot
			if read == "a listing at 7" {
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "in_progress", Rank: "B",
					Parent: &under, LastSeq: 7}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("the listing of %s at 7: %v", writeChild, err)
				}
			} else {
				client := r.w.dispatch.(listedProofLog).eventLogDispatch
				client.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "in_progress",
					Rank: "B", Parent: &under, LastSeq: 7}}
				if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Reload: true}, nil) {
					t.Fatalf("the issue worker took no read of %s", writeChild)
				}
			}
			testwait.Eventually(t, "the issue worker runs what the read at 7 hands it", func() bool {
				r.queue.mu.Lock()
				defer r.queue.mu.Unlock()
				return len(r.queue.issues) == 0
			})
			if got := r.child(); got.LastDispatchSeq != 7 || got.StoppedBy == "" || !r.taken(5) {
				t.Fatalf("%s after %s = cursor %d, stopped by %q at %d, notice at 5 taken %t, receipt of %s at %d, a retry owed %t; "+
					"want the stop of the label removal taken at 7 from the current facts, and the notice at 5 taken at its own event once that stop passed the move at 4 it waited for",
					writeChild, read, got.LastDispatchSeq, got.StoppedBy, got.StopSeq, r.taken(5), listedProofSource, r.receipt(), r.queue.owesRetry())
			}
		})
	}
}

func TestAWaitingStopNoticeIsTakenBeforeTheTodoThatFollowsTheParkInTheSameRead(t *testing.T) {
	t.Parallel()
	done := listedProofDone()
	r := newListedProofRig(t, []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		listedProofComment(4),
		listedProofMove(5, listedProofPerson, "todo", false),
		listedProofNotice(6, 9),
		listedProofMove(7, listedProofPerson, "backlog", false),
		listedProofMove(8, listedProofPerson, "todo", false),
	}, done)
	r.notice(6)
	if got := r.child(); got.StoppedBy != "" || got.LastDispatchSeq != 3 || r.taken(6) {
		t.Fatalf("%s after its notice at 6 = stopped by %q, cursor %d, notice taken %t; want the notice left untaken for the move at 5 its record has not taken",
			writeChild, got.StoppedBy, got.LastDispatchSeq, r.taken(6))
	}
	r.snaps.mu.Lock()
	r.snaps.snapshot.Revision, r.snaps.snapshot.Status = 8, "todo"
	r.snaps.mu.Unlock()
	if !r.queue.offer(t.Context(), intake.IssueHint{Issue: writeChild, Reload: true}, nil) {
		t.Fatalf("the issue worker took no read of %s", writeChild)
	}
	testwait.Eventually(t, "the issue worker runs the read at 8", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	if got := r.child(); got.StoppedBy != "" || !r.taken(6) || r.receipt() != 9 {
		t.Fatalf("%s after the read at 8 = cursor %d, status %s, phase %s, stopped by %q at %d, generation %d, re-admitted at %d, notice at 6 taken %t, receipt of %s at %d; "+
			"want the notice at 6 taken right after the park at 7 passed the move at 5, before the person's todo at 8, which then leaves the issue unheld",
			writeChild, got.LastDispatchSeq, got.Status, got.Phase, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq, r.taken(6), listedProofSource, r.receipt())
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
