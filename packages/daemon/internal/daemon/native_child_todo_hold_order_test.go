package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

type heldChildLog struct {
	*eventLogDispatch
}

func (d heldChildLog) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(key, after, d.logs[key])
}

type heldChildRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	snaps *heldChildSnapshots
}

func newHeldChildRig(t *testing.T, log []json.RawMessage, applied int64, seed func(context.Context, pgx.Tx, *record.Postgres) error) heldChildRig {
	t.Helper()
	w, client, _ := writeBoard(t, "todo", 7, log, nil)
	w.dispatch = heldChildLog{client}
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild,
		Parent: &parent, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "in_progress", Rank: "B",
		LastDispatchSeq: applied, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if seed != nil {
		seedCatchUp(t, w.pool, seed)
	}
	snaps := &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo",
		Revision: applied, Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}}
	queue, err := newTaskIssueQueue(w, snaps, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	close(ready)
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return heldChildRig{t: t, w: w, queue: queue, snaps: snaps}
}

func (r heldChildRig) event(status string, seq int64) {
	r.t.Helper()
	if _, err := r.queue.applyLifecycle(r.t.Context(), r.snaps.at(status, seq), nativeLifecycleHint(writeChild, seq), r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the %s of %s at its own %d: %v", status, writeChild, seq, err)
	}
}

func (r heldChildRig) notice(seq int64) {
	r.t.Helper()
	r.snaps.at("todo", seq)
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.queue.applyStopReached(r.t.Context(), hint, r.queue.work.dispatch.IssueEvent); err != nil {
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

func (r heldChildRig) recovered(seq int64) {
	r.t.Helper()
	snapshot, under := r.snaps.at("todo", seq), writeRoot
	todo := &report.TaskLifecycleEvent{ID: 1000 + seq, Seq: seq, By: writeChild, BySeq: seq - 1, ClearsSeq: seq - 1, Status: "todo", Parent: writeRoot,
		Actor: report.TaskLifecycleActor{Kind: "user", ID: "a-person"}}
	snapshot.Lifecycle = &report.TaskLifecycle{Resumed: todo}
	row := dispatch.Issue{Key: writeChild, Project: "CAPTURE", Title: writeChild, Status: "todo", Rank: "B", Parent: &under, LastSeq: seq, ResolvedRepo: "acme/widgets"}
	if _, err := r.queue.applySnapshotLifecycleEvent(r.t.Context(), snapshot, row, *readIssue(r.t, r.w.pool, writeChild), todo); err != nil {
		r.t.Fatalf("the todo of %s at %d, as Dispatch's workflow read shows it: %v", writeChild, seq, err)
	}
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

// TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume: Dispatch sequences are per issue, so a
// todo compares only with the event that holds the issue in the issue's own log. writeChild applied
// its log through 4. A person's todo is at its own 5. Then writeRoot's stop, at writeRoot's own 8,
// marked it on its walk (stop_seq 0) and took the fence, and Dispatch wrote writeChild's notice of
// that stop at writeChild's own 6. The todo at 5 was made before the stop and must leave the hold,
// whether the issue worker takes the events or the listing hands them over. The notice at 6 records
// the hold's own sequence though its fence claim is a duplicate, and the todo at 7 clears the hold.
// A notice does not move writeChild's cursor, so the issue worker that takes the todo at 7 from the
// listing first reads writeChild's log after its cursor for a stop it missed: the Dispatch stand-in
// serves that log page by page, as Dispatch does.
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
			if tc.listing {
				r.listing(5)
			} else {
				r.event("todo", 5)
			}
			r.held("after its todo at 5, made before the stop", writeRoot, 0)
			if tc.listing {
				r.listing(6)
			} else {
				r.notice(6)
			}
			r.held("after its notice at 6, whose fence the walk took", writeRoot, 6)
			if tc.listing {
				r.listing(7)
			} else {
				r.event("todo", 7)
			}
			r.resumed("after its todo at 7, made after the stop", 7)
		})
	}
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
// itself. A notice with no source can be of any stop by an issue of another project. A todo after that
// event records it and resumes; a todo before it, or a log that shows none, leaves the hold. Only where
// that log shows each event through the todo is the missing notice itself the proof that the stop came
// while the issue was closed, so the todo resumes. The listing hands the todo to the issue worker, which
// proves it the same way, and so does a todo that Dispatch's workflow read shows with another hold.
func TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	todo := func(seq int64) json.RawMessage { return nativeStatusMove(writeChild, seq, person, "todo", fields()) }
	notice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	}
	edits := func(seqs ...int64) []json.RawMessage {
		log := make([]json.RawMessage, 0, len(seqs))
		for _, seq := range seqs {
			retitle := fields()
			retitle["changed"] = []string{"title"}
			log = append(log, nativeStatusMove(writeChild, seq, person, "in_progress", retitle))
		}
		return log
	}
	park := nativeStatusMove(writeChild, 5, person, "backlog", fields())
	hidden := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"cause": "backlog"})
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
		recovered     bool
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
		{name: "a notice with no source below the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "a notice with no source above the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 4, todo: 5},
		{name: "a notice with no source below the todo, held by an issue of its own project", by: writeRoot,
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7},
		{name: "its own backlog below the todo", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 3, person, "backlog", fields()), todo(4)}, applied: 3, todo: 4, resumes: true},
		{name: "no notice in a log that shows each event", by: writeRoot, log: append(edits(1, 2, 3, 4), park, todo(6)), applied: 5, todo: 6, resumes: true},
		{name: "no notice in a log that shows each event, and the listing hands the todo over", by: writeRoot,
			log: append(edits(1, 2, 3, 4), todo(5)), applied: 4, todo: 5, listing: true, resumes: true},
		{name: "no notice in a log that shows each event, and the workflow read shows the todo", by: writeRoot,
			log: append(edits(1, 2, 3, 4), park, todo(6)), applied: 5, todo: 6, recovered: true, resumes: true},
		{name: "its notice above the todo that the workflow read shows", by: writeRoot,
			log: append(edits(1, 2, 3, 4), park, todo(6), notice(7)), applied: 5, todo: 6, recovered: true},
		{name: "no notice in a log that misses an event", by: writeRoot, log: append(edits(1, 2, 4), todo(5), edits(6)[0]), applied: 4, todo: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, tc.applied, heldBy(tc.by))
			r.held("as the hold stood before stop_seq", tc.by, 0)
			switch {
			case tc.listing:
				r.listing(tc.todo)
			case tc.recovered:
				r.recovered(tc.todo)
			default:
				r.event("todo", tc.todo)
			}
			if tc.resumes {
				r.resumed("after its todo, which its log proves later than the event that holds it", tc.todo)
				return
			}
			r.held("after its todo, which its log does not prove later than the event that holds it", tc.by, 0)
		})
	}
	t.Run("a log that ends before the todo", func(t *testing.T) {
		t.Parallel()
		r := newHeldChildRig(t, edits(1, 2, 3, 4), 4, heldBy(writeRoot))
		if hold, err := r.queue.existingHoldOf(t.Context(), writeChild, 5); err != nil || hold != (provenHold{by: writeRoot}) {
			t.Fatalf("the hold of %s by a log that ends at 4, for its todo at 5, is %+v, %v; want %s at no event", writeChild, hold, err, writeRoot)
		}
	})
}
