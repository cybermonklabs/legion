package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldChildSnapshots struct {
	dispatch.TaskIssueClient
	mu       sync.Mutex
	snapshot dispatch.WorkflowSnapshot
}

func (s *heldChildSnapshots) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot, nil
}

func (s *heldChildSnapshots) at(status string, seq int64) dispatch.WorkflowSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.Status, s.snapshot.Revision = status, seq
	return s.snapshot
}

type heldChildPagedDispatch struct {
	heldChildObservedDispatch
}

func (b heldChildPagedDispatch) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, b.logs[issue])
}

type heldChildRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	snaps *heldChildSnapshots
	logs  *syncBuffer
}

func newHeldChildRig(t *testing.T, log []json.RawMessage, applied int64, seed func(context.Context, pgx.Tx, *record.Postgres) error) heldChildRig {
	t.Helper()
	w, _, logs := writeBoard(t, "todo", 7, log, nil)
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "in_progress", Rank: "B",
		LastDispatchSeq: applied, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if seed != nil {
		seedCatchUp(t, w.pool, seed)
	}
	snaps := &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo",
		Revision: applied, Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}}
	queue, err := newTaskIssueQueue(w, snaps, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	close(ready)
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return heldChildRig{t: t, w: w, queue: queue, snaps: snaps, logs: logs}
}

func (r heldChildRig) event(status string, seq int64) {
	r.t.Helper()
	if _, err := r.queue.applyLifecycle(r.t.Context(), r.snaps.at(status, seq), nativeLifecycleHint(writeChild, seq)); err != nil {
		r.t.Fatalf("the %s of %s at its own %d: %v", status, writeChild, seq, err)
	}
}

func (r heldChildRig) notice(seq int64) {
	r.t.Helper()
	r.snaps.at("todo", seq)
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.queue.applyStopReached(r.t.Context(), hint); err != nil {
		r.t.Fatalf("the notice at %d of the stop of %s that reached %s: %v", seq, writeRoot, writeChild, err)
	}
}

func (r heldChildRig) listing(seq int64) {
	r.t.Helper()
	r.snaps.at("todo", seq)
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
		Parent: &under, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", writeChild, seq, err)
	}
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "held-child-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the listing of %s at %d: %v", writeChild, seq, err)
	}
	testwait.Eventually(r.t, "the issue worker runs what the listing handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r heldChildRig) held(when string, by string, stopSeq int64) {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, writeChild)
	if got.StoppedBy != by || got.StopSeq != stopSeq || got.Generation != 1 || got.ReadmittedSeq != 0 {
		r.t.Fatalf("%s %s = stopped by %q at its own %d, generation %d, re-admitted at %d; want it held by %s at its own %d, generation 1, no re-admission",
			writeChild, when, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq, by, stopSeq)
	}
}

func (r heldChildRig) resumed(when string, todo int64) {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, writeChild)
	if got.StoppedBy != "" || got.StopSeq != 0 || got.Generation != 2 || got.ReadmittedSeq != todo {
		r.t.Fatalf("%s %s = stopped by %q at its own %d, generation %d, re-admitted at %d; want no hold, generation 2, re-admitted at its todo at %d",
			writeChild, when, got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq, todo)
	}
}

type heldChildListingObserver struct {
	mu        sync.Mutex
	committed map[int64]int
	finished  map[int64]bool
	stopReads atomic.Int64
}

type heldChildObservedDispatch struct {
	*eventLogDispatch
	observed *heldChildListingObserver
}

func (b heldChildObservedDispatch) IssueEvent(ctx context.Context, issue string, event int64) (json.RawMessage, bool, error) {
	raw, found, err := b.eventLogDispatch.IssueEvent(ctx, issue, event)
	if issue == writeChild && event == 1006 && found && err == nil {
		b.observed.stopReads.Add(1)
	}
	return raw, found, err
}

func (r heldChildRig) observeListingWorker() *heldChildListingObserver {
	observed := &heldChildListingObserver{committed: make(map[int64]int), finished: make(map[int64]bool)}
	r.w.dispatch = heldChildObservedDispatch{eventLogDispatch: r.w.dispatch.(*eventLogDispatch), observed: observed}
	r.queue.lifecycleHandlers = append(r.queue.lifecycleHandlers, taskLifecycleFactWrite(func(ctx context.Context, _ pgx.Tx, fact intake.Fact) error {
		var seq int64
		switch f := fact.(type) {
		case intake.DispatchIssue:
			if f.Key == writeChild {
				seq = f.Seq
			}
		case intake.StopReached:
			if f.Issue == writeChild {
				seq = f.Seq
			}
		}
		if seq != 0 {
			intake.OnCommitBeforeNextFact(ctx, func() {
				observed.mu.Lock()
				defer observed.mu.Unlock()
				observed.committed[seq]++
			})
		}
		return nil
	}))
	r.queue.apply = func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if hint.Issue == writeChild && hint.Event == 1000+hint.Revision {
			observed.mu.Lock()
			defer observed.mu.Unlock()
			observed.finished[hint.Event] = true
		}
		return nil
	}
	return observed
}

func (r heldChildRig) observedListing(observed *heldChildListingObserver, seq int64) {
	r.t.Helper()
	r.listing(seq)
	event := 1000 + seq
	what := fmt.Sprintf("the queued listing event %d at child sequence %d to finish", event, seq)
	failure := testwait.Until(r.t, what, func() (string, bool) {
		for _, fields := range loggedMessages(r.t, r.logs.String(), "could not replay an event a listing left to the issue worker") {
			if fields["issue"] == writeChild && fields["event"] == float64(event) && fields["seq"] == float64(seq) {
				return fmt.Sprint(fields["error"]), true
			}
		}
		observed.mu.Lock()
		defer observed.mu.Unlock()
		return "", observed.finished[event]
	})
	if failure != "" {
		r.t.Errorf("queued listing event %d at child sequence %d returned: %s", event, seq, failure)
	} else {
		r.t.Logf("queued listing event %d at child sequence %d reached the end of reconcile", event, seq)
	}
}

func (r heldChildRig) listingReceipt(observed *heldChildListingObserver, seq int64, want int) {
	r.t.Helper()
	id := intake.DispatchEventID(1000 + seq)
	receipts, err := intake.Applied(r.t.Context(), r.w.pool, "dispatch", []string{id})
	if err != nil {
		r.t.Fatalf("read Dispatch event %s's receipt: %v", id, err)
	}
	observed.mu.Lock()
	committed := observed.committed[seq]
	observed.mu.Unlock()
	r.t.Logf("Dispatch event %s at child sequence %d: receipt=%t, committed handler calls=%d", id, seq, receipts[id], committed)
	if receipts[id] != (want != 0) || committed != want {
		r.t.Errorf("Dispatch event %s at child sequence %d: receipt=%t, committed handler calls=%d, want receipt=%t and calls=%d",
			id, seq, receipts[id], committed, want != 0, want)
	}
}

type heldChildStopEffects struct {
	fence   record.StopSeen
	endRows int
	cursor  int64
}

func (r heldChildRig) stopEffects() heldChildStopEffects {
	r.t.Helper()
	got, err := store.ReadOnly(r.t.Context(), r.w.pool, "read the child stop effects", func(ctx context.Context, tx pgx.Tx) (heldChildStopEffects, error) {
		seen, err := record.NewStore().StopsSeen(ctx, tx, writeChild)
		if err != nil {
			return heldChildStopEffects{}, err
		}
		if len(seen) != 1 || seen[writeRoot].BySeq != 8 {
			return heldChildStopEffects{}, fmt.Errorf("child stop fences = %+v, want only %s at its own sequence 8", seen, writeRoot)
		}
		effects := heldChildStopEffects{fence: seen[writeRoot]}
		err = tx.QueryRow(ctx, `select last_dispatch_seq, (select count(*) from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session')
			from issues where key = $1`, writeChild).Scan(&effects.cursor, &effects.endRows)
		return effects, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r heldChildRig) replayStopNotice(observed *heldChildListingObserver) {
	r.t.Helper()
	before := r.stopEffects()
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}
	reads := observed.stopReads.Load()
	completed := make(chan error, 1)
	if !r.queue.offer(r.t.Context(), hint, func(err error) { completed <- err }) {
		r.t.Fatalf("the issue worker refused to enqueue the duplicate stop event %d", hint.Event)
	}
	if err := testwait.Receive(r.t, "the queued duplicate stop event 1006 to finish", completed); err != nil {
		r.t.Errorf("queued duplicate stop event %d at child sequence %d returned: %v", hint.Event, hint.Revision, err)
	}
	if got := observed.stopReads.Load(); got != reads+1 {
		r.t.Fatalf("replaying event 1006 read it %d more times, want one stored stop read", got-reads)
	}
	r.listingReceipt(observed, 6, 1)
	r.held("after the duplicate stop notice at 6", writeRoot, 6)
	after := r.stopEffects()
	if after.fence.BySeq != before.fence.BySeq || !after.fence.At.Equal(before.fence.At) ||
		after.endRows != before.endRows || after.cursor != before.cursor {
		r.t.Fatalf("replaying event 1006 changed the stop effects from %+v to %+v", before, after)
	}
	r.t.Logf("replayed stop event 1006 at child sequence 6: source fence %s/%d, cursor %d, end-session rows %d unchanged",
		writeRoot, after.fence.BySeq, after.cursor, after.endRows)
}

// TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume: Dispatch sequences are per issue, so a
// todo compares only with the event that holds the issue in the issue's own log. writeChild applied
// its log through 4. A person's todo is at its own 5. Then writeRoot's stop, at writeRoot's own 8,
// marked it on its walk (stop_seq 0) and took the fence, and Dispatch wrote writeChild's notice of
// that stop at writeChild's own 6. The todo at 5 was made before the stop and must leave the hold,
// whether the issue worker takes the events or the listing hands them over. The notice at 6 records
// the hold's own sequence though its fence claim is a duplicate, and the todo at 7 clears the hold.
func TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	todo := func(seq int64) json.RawMessage {
		return nativeStatusMove(writeChild, seq, person, "todo", map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}})
	}
	notice := issueEvent(writeChild, 6, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	walked := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot); err != nil {
			return err
		}
		_, err := records.ClaimStopSeen(ctx, tx, writeChild, writeRoot, 8, time.Now())
		return err
	}
	for _, tc := range []struct {
		name    string
		listing bool
	}{
		{name: "the issue worker takes each event"},
		{name: "the listing hands each event to the issue worker", listing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, []json.RawMessage{todo(5), notice, todo(7)}, 4, walked)
			r.held("after the walk", writeRoot, 0)
			var observed *heldChildListingObserver
			if tc.listing {
				observed = r.observeListingWorker()
				r.w.dispatch = heldChildPagedDispatch{heldChildObservedDispatch: r.w.dispatch.(heldChildObservedDispatch)}
				r.observedListing(observed, 5)
				r.listingReceipt(observed, 5, 1)
			} else {
				r.event("todo", 5)
			}
			r.held("after its todo at 5, made before the stop", writeRoot, 0)
			if tc.listing {
				r.observedListing(observed, 6)
				r.listingReceipt(observed, 6, 1)
			} else {
				r.notice(6)
			}
			r.held("after its notice at 6, whose fence the walk took", writeRoot, 6)
			if tc.listing {
				r.replayStopNotice(observed)
				r.observedListing(observed, 7)
				r.listingReceipt(observed, 7, 1)
			} else {
				r.event("todo", 7)
			}
			r.resumed("after its todo at 7, made after the stop", 7)
		})
	}
	t.Run("a title edit at todo leaves the listing worker empty and the child held", func(t *testing.T) {
		t.Parallel()
		edit := issueEvent(writeChild, 7, "issue.updated", person, map[string]any{
			"key": writeChild, "parent": writeRoot, "rank": "B", "status": "todo", "title": "Renamed while at todo",
			"resolved_repo": "acme/widgets", "labels": []string{}, "changed": []string{"title"},
		})
		r := newHeldChildRig(t, []json.RawMessage{todo(5), notice, edit}, 4, walked)
		observed := r.observeListingWorker()
		r.event("todo", 5)
		r.notice(6)
		r.listingReceipt(observed, 5, 1)
		r.listingReceipt(observed, 6, 1)
		r.held("before listing the title edit at 7", writeRoot, 6)
		r.listing(7)
		r.listingReceipt(observed, 7, 0)
		r.held("after the queue drained without taking a Todo at 7", writeRoot, 6)
	})
}

// TestANativeIssuesOwnBacklogHoldsUntilItsOwnLaterTodo: a hold from the issue's own backlog at its
// own 3 records 3, and its todo at 4 clears it.
func TestANativeIssuesOwnBacklogHoldsUntilItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	r := newHeldChildRig(t, []json.RawMessage{nativeStatusMove(writeChild, 3, person, "backlog", fields()),
		nativeStatusMove(writeChild, 4, person, "todo", fields())}, 2, nil)
	r.event("backlog", 3)
	r.held("after its own backlog at 3", writeChild, 3)
	r.event("todo", 4)
	r.resumed("after its own todo at 4", 4)
}

// TestANativeHeldChildResumesOnlyOnItsOwnMoveToTodo: writeChild is held at todo, its person's todo at
// its own 5 kept by the notice at 6 of writeRoot's stop. Only the issue's own authorized move back
// to todo clears that hold: a person's retitle at 8 while at todo leaves it, and the person's move
// to todo at 9 clears it and re-enters the child on that move.
func TestANativeHeldChildResumesOnlyOnItsOwnMoveToTodo(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	retitle := fields()
	retitle["title"], retitle["changed"] = "a new title", []string{"title"}
	notice := issueEvent(writeChild, 6, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	walked := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot); err != nil {
			return err
		}
		_, err := records.ClaimStopSeen(ctx, tx, writeChild, writeRoot, 8, time.Now())
		return err
	}
	r := newHeldChildRig(t, []json.RawMessage{nativeStatusMove(writeChild, 5, person, "todo", fields()), notice,
		nativeStatusMove(writeChild, 8, person, "todo", retitle), nativeStatusMove(writeChild, 9, person, "todo", fields())}, 4, walked)
	r.event("todo", 5)
	r.notice(6)
	r.held("at todo, its todo at 5 kept by the notice at 6", writeRoot, 6)
	r.event("todo", 8)
	r.held("after a person's retitle at 8 while at todo", writeRoot, 6)
	r.event("todo", 9)
	r.resumed("after the person's move to todo at 9", 9)
}

// TestARedeliveredTodoOlderThanTheAppliedNoticeLeavesTheHold is the live cross-project-stop run's
// order (diag-run-ddc3, finding 1). writeChild applied its log through its person's todo at its own
// 5. writeRoot's stop marked it on its walk, and the notice at its own 11 applied while its cursor
// stayed at 5. Then the stream delivers the todo at 5 again. That todo is older than the event that
// holds writeChild, so the hold stays.
func TestARedeliveredTodoOlderThanTheAppliedNoticeLeavesTheHold(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	todo := nativeStatusMove(writeChild, 5, person, "todo", map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}})
	notice := issueEvent(writeChild, 11, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	walked := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot); err != nil {
			return err
		}
		_, err := records.ClaimStopSeen(ctx, tx, writeChild, writeRoot, 8, time.Now())
		return err
	}
	r := newHeldChildRig(t, []json.RawMessage{todo, notice}, 5, walked)
	r.notice(11)
	if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != writeRoot || got.Generation != 1 || got.LastDispatchSeq != 5 {
		t.Fatalf("premise: %s after its notice at 11 = stopped by %q, generation %d, cursor %d; want it held by %s at generation 1 with its cursor at 5, as in the live run",
			writeChild, got.StoppedBy, got.Generation, got.LastDispatchSeq, writeRoot)
	}
	r.event("todo", 5)
	r.held("after its todo at 5 came again", writeRoot, 11)
}

// TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog: a hold from before stop_seq existed,
// or a walk mark whose own notice applied before the notice recorded its sequence, records 0. A todo
// meets it, and the issue worker reads the issue's own log for the event that holds it: the issue's
// newest issue.stopped notice of the stop that holds it, or its own newest stop event where it holds
// itself. A todo after that event records it and resumes; a todo before it, or a log that shows none,
// leaves the hold. The listing hands the todo to the issue worker, which proves it the same way.
func TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	todo := func(seq int64) json.RawMessage { return nativeStatusMove(writeChild, seq, person, "todo", fields()) }
	notice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	}
	heldBy := func(by string) func(context.Context, pgx.Tx, *record.Postgres) error {
		return func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, by); err != nil {
				return err
			}
			if by == writeChild {
				return nil
			}
			_, err := records.ClaimStopSeen(ctx, tx, writeChild, by, 8, time.Now())
			return err
		}
	}
	for _, tc := range []struct {
		name          string
		by            string
		log           []json.RawMessage
		applied, todo int64
		listing       bool
		resumes       bool
	}{
		{name: "its notice below the todo", by: writeRoot, log: []json.RawMessage{notice(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "its notice below the todo, which the listing hands over", by: writeRoot, log: []json.RawMessage{notice(6), todo(7)},
			applied: 6, todo: 7, listing: true, resumes: true},
		{name: "its notice above the todo", by: writeRoot, log: []json.RawMessage{todo(5), notice(6)}, applied: 4, todo: 5},
		{name: "its notice above the todo, and the listing hands the todo over first", by: writeRoot, log: []json.RawMessage{todo(5), notice(6)},
			applied: 4, todo: 5, listing: true},
		{name: "no notice in its log", by: writeRoot, log: []json.RawMessage{todo(7)}, applied: 6, todo: 7},
		{name: "no notice in its log, and the listing hands the todo over", by: writeRoot, log: []json.RawMessage{todo(7)},
			applied: 6, todo: 7, listing: true},
		{name: "its own backlog below the todo", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 3, person, "backlog", fields()), todo(4)}, applied: 3, todo: 4, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, tc.applied, heldBy(tc.by))
			r.held("as the hold stood before stop_seq", tc.by, 0)
			if tc.listing {
				r.listing(tc.todo)
			} else {
				r.event("todo", tc.todo)
			}
			if tc.resumes {
				r.resumed("after its todo, which its log proves later than the event that holds it", tc.todo)
				return
			}
			r.held("after its todo, which its log does not prove later than the event that holds it", tc.by, 0)
		})
	}
}
