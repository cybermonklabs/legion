package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

type listedProofGate struct {
	dispatch.Client
	event   int64
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	failed  chan struct{}
}

func (g *listedProofGate) wait(ctx context.Context, key string, id int64) error {
	var err error
	if key == writeChild && id == g.event {
		g.once.Do(func() {
			close(g.reached)
			defer close(g.failed)
			select {
			case <-g.release:
			case <-ctx.Done():
			}
			err = errors.New("dispatch: the read of the event timed out")
		})
	}
	return err
}

func (g *listedProofGate) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := g.wait(ctx, key, id); err != nil {
		return nil, false, err
	}
	return g.Client.IssueEvent(ctx, key, id)
}

func (g *listedProofGate) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := g.Client.EventsPage(ctx, key, after)
	if err != nil || key != writeChild {
		return page, err
	}
	for i, raw := range page.Events {
		var head struct {
			ID  int64 `json:"id"`
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, err
		}
		if head.ID != g.event {
			continue
		}
		if i > 0 {
			page.Events, page.Last, page.More = page.Events[:i], head.Seq-1, true
			return page, nil
		}
		if err := g.wait(ctx, key, head.ID); err != nil {
			return dispatch.EventPage{}, err
		}
		break
	}
	return page, nil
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

func requireNoticeRetriedByEvent(t *testing.T, r listedProofRig, child record.Issue, arm string, todoMissed bool) {
	t.Helper()
	owed := []int64{1005, 1006}
	if !todoMissed {
		r.snaps.at(5, false)
		if err := r.queue.reconcile(t.Context(), nativeLifecycleHint(writeChild, 5)); err != nil {
			t.Fatalf("the todo at 5 of %s: %v", writeChild, err)
		}
		owed = owed[1:]
	}
	gate := &listedProofGate{Client: r.w.dispatch, event: 1006, reached: make(chan struct{}), release: make(chan struct{}), failed: make(chan struct{})}
	r.w.dispatch = gate
	r.listOnly(7, false, writeChild)
	r.settle()
	select {
	case <-gate.reached:
	case <-time.After(30 * time.Second):
		t.Fatalf("the issue worker read no notice at 6 within 30s of the listing at 7 after readmission at 5")
	}
	wantGeneration, wantReadmitted, wantCursor := child.Generation+1, int64(5), int64(5)
	if todoMissed {
		wantGeneration, wantReadmitted, wantCursor = child.Generation, child.ReadmittedSeq, child.LastDispatchSeq
	}
	if got := r.child(); got.ReadmittedSeq != wantReadmitted || got.LastDispatchSeq != wantCursor || got.StoppedBy != "" || got.Generation != wantGeneration {
		t.Fatalf("%s while its notice at 6 is read = generation %d, re-admitted at %d, cursor %d, stopped by %q; want generation %d, re-admitted at %d, cursor %d and no stop",
			writeChild, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy, wantGeneration, wantReadmitted, wantCursor)
	}
	if arm == listedRetrySecondListing {
		r.listOnly(7, false, writeChild)
		r.settle()
		select {
		case <-gate.failed:
			t.Fatalf("the second listing of %s at 7 waited for the issue worker's read of its notice at 6", writeChild)
		default:
		}
		if got := r.child(); got.LastDispatchSeq != wantCursor || got.StoppedBy != "" {
			t.Fatalf("%s after the second listing at 7 = cursor %d, stopped by %q; want the cursor left at %d, before the notice at 6 the issue worker has not taken",
				writeChild, got.LastDispatchSeq, got.StoppedBy, wantCursor)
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
		if want := map[string][]int64{listedRetryQueueFull: owed, listedRetryOneSlotFree: nil}[arm]; !slices.Equal(events, want) || reads != 0 {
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
	if got.StoppedBy != listedProofSource || bySeq != 9 || !taken || got.Generation != child.Generation+1 || got.ReadmittedSeq != 5 {
		t.Fatalf("%s after the retry = stopped by %q, receipt of %s at %d, notice at 6 taken %t, generation %d re-admitted at %d; want the notice at 6 settled at its own event: held by %s, its receipt at 9, in the run the move at 5 opened",
			writeChild, got.StoppedBy, listedProofSource, bySeq, taken, got.Generation, got.ReadmittedSeq, listedProofSource)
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
		noticeFirst bool
		failRead    bool
		todoMissed  bool
		retry       string
	}{
		{name: "the listing takes the edit at 7 first, the notice at 6", notice: 6},
		{name: "the issue worker takes the edit at 7 first, the notice at 6", notice: 6, workerFirst: true},
		{name: "the issue worker takes the notice at 6 after missing the todo at 5", notice: 6, noticeFirst: true},
		{name: "the listing takes the edit at 7 first, the notice at 4 before the move", notice: 4},
		{name: "the first read of the notice at 6 fails, a second listing at 7 meanwhile", notice: 6, failRead: true, retry: listedRetrySecondListing},
		{name: "the first read of the notice at 6 fails, no second listing", notice: 6, failRead: true},
		{name: "the first read of the notice at 6 fails, both of the issue's slots held at the retry", notice: 6, failRead: true, retry: listedRetryQueueFull},
		{name: "the first read of the notice at 6 fails, one of the issue's slots held at the retry", notice: 6, failRead: true, retry: listedRetryOneSlotFree},
		{name: "the first read of the notice at 6 fails, a restart with the cursor persisted at 7", notice: 6, failRead: true, retry: listedRetryRestart},
		{name: "the first read of the missed todo at 5 and the notice at 6 fails, a second listing at 7 meanwhile", notice: 6, failRead: true, todoMissed: true,
			retry: listedRetrySecondListing},
		{name: "the first read of the missed todo at 5 and the notice at 6 fails, no second listing", notice: 6, failRead: true, todoMissed: true},
		{name: "the first read of the missed todo at 5 and the notice at 6 fails, both of the issue's slots held at the retry", notice: 6, failRead: true, todoMissed: true,
			retry: listedRetryQueueFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			log := []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				issueEvent(writeChild, 4, "message.created", listedProofPerson, map[string]any{"body": "before the move"}),
				listedProofMove(5, listedProofPerson, "todo", false),
				issueEvent(writeChild, 6, "message.created", listedProofPerson, map[string]any{"body": "after the move"}),
				listedProofMove(7, listedProofPerson, "todo", false, "title"),
			}
			log[tc.notice-3] = listedProofNotice(tc.notice, 9)
			var roots []record.Issue
			if tc.failRead {
				roots = append(roots, liveProofRoot())
			}
			r := newListedProofRig(t, log, child, roots...)
			r.serveNumberedHistory()
			if tc.failRead {
				requireNoticeRetriedByEvent(t, r, child, tc.retry, tc.todoMissed)
				return
			}

			if tc.workerFirst {
				r.edit(7)
				applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{intake.DispatchEventID(1006)})
				if err != nil {
					t.Fatalf("read whether the issue worker took the notice at 6: %v", err)
				}
				if got := r.child(); !applied[intake.DispatchEventID(1006)] || got.Generation != child.Generation+1 || got.StoppedBy != listedProofSource {
					t.Fatalf("%s after the edit at 7 and before the listing = notice at 6 taken %t, generation %d, stopped by %q; want the run the move at 5 opened, held by the notice at 6",
						writeChild, applied[intake.DispatchEventID(1006)], got.Generation, got.StoppedBy)
				}
			}
			if tc.noticeFirst {
				r.snaps.at(7, false)
				if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}); err != nil {
					t.Fatalf("the notice at 6 after its missed todo at 5: %v", err)
				}
				if got := r.child(); got.StoppedBy != listedProofSource || got.ReadmittedSeq != 5 || got.Generation != 3 || r.starts() != 0 {
					t.Fatalf("the live notice at 6 lost its preceding todo or hold before any listing: issue=%+v starts=%d", got, r.starts())
				}
			}
			r.listing(7, false)
			if tc.notice > 5 {
				testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the issue worker takes the notice at 6 the listing found after the move at 5", func() bool {
					return r.child().StoppedBy == listedProofSource
				})
				got := r.child()
				if got.ReadmittedSeq != 5 || got.Generation != child.Generation+1 || r.starts() != 0 {
					t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at sequence %d, %d start rows, stopped by %q; want the run the move at 5 opened, held by %s with no start",
						writeChild, got.Generation, got.ReadmittedSeq, r.starts(), got.StoppedBy, listedProofSource)
				}
				var receipt int64
				var todoTaken, noticeTaken bool
				if err := r.w.pool.QueryRow(t.Context(), `select
					coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0),
					exists (select 1 from processed_events where source = 'dispatch' and event_id = $3),
					exists (select 1 from processed_events where source = 'dispatch' and event_id = $4)`,
					writeChild, listedProofSource, intake.DispatchEventID(1005), intake.DispatchEventID(1006)).
					Scan(&receipt, &todoTaken, &noticeTaken); err != nil {
					t.Fatal(err)
				}
				if got.StopSeq != 6 || receipt != 9 || !todoTaken || !noticeTaken {
					t.Fatalf("the run reopened at 5 is held at %d with receipt %d, todo processed %t and notice processed %t; want stop 6, receipt 9 and both original events",
						got.StopSeq, receipt, todoTaken, noticeTaken)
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
