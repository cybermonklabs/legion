package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

type heldChildRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	snaps *heldChildSnapshots
}

func newHeldChildRig(t *testing.T, log []json.RawMessage, applied int64, seed func(context.Context, pgx.Tx, *record.Postgres) error) heldChildRig {
	t.Helper()
	w, _, _ := writeBoard(t, "todo", 7, log, nil)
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
	return heldChildRig{t: t, w: w, queue: queue, snaps: snaps}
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
// itself. A todo after that event records it and resumes; a todo before it, or a log that shows none,
// leaves the hold. The listing hands the todo to the issue worker, which proves it the same way.
func TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	todo := func(seq int64) json.RawMessage { return nativeStatusMove(writeChild, seq, person, "todo", fields()) }
	notice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	}
	otherNotice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"by": "OTHER-2", "by_seq": 12, "cause": "backlog"})
	}
	hidden := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"cause": "backlog"})
	}
	removedLabel := func(seq int64) json.RawMessage {
		payload := fields()
		payload["changed"], payload["legion_label_change"] = []string{"labels"}, "removed"
		return nativeStatusMove(writeChild, seq, person, "todo", payload)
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
		name                  string
		by                    string
		log                   []json.RawMessage
		applied, todo, notice int64
		known                 int64
		proof                 int64
		listing               bool
		resumes               bool
	}{
		{name: "its notice below the todo", by: writeRoot, log: []json.RawMessage{notice(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "its notice below the todo, which the listing hands over", by: writeRoot, log: []json.RawMessage{notice(6), todo(7)},
			applied: 6, todo: 7, listing: true, resumes: true},
		{name: "another source's later notice does not date the unknown named hold", by: writeRoot,
			log: []json.RawMessage{notice(4), todo(5), otherNotice(7), todo(8)}, applied: 3, todo: 5, proof: 4, resumes: true},
		{name: "a later todo also clears the unknown named hold dated by its own notice", by: writeRoot,
			log: []json.RawMessage{notice(4), todo(5), otherNotice(7), todo(8)}, applied: 3, todo: 8, proof: 4, resumes: true},
		{name: "an ancestor notice below todo ignores a later managing parent park", by: writeRoot,
			log: []json.RawMessage{notice(4), todo(5), nativeStatusMove(writeChild, 6,
				dispatch.Actor{Kind: "session", ID: "ses-parent"}, "backlog",
				map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}, "status_role": "managing_parent"})},
			applied: 4, todo: 5, resumes: true},
		{name: "its notice above the todo", by: writeRoot, log: []json.RawMessage{todo(5), notice(6)}, applied: 4, todo: 5},
		{name: "its notice above the todo, and the listing hands the todo over first", by: writeRoot, log: []json.RawMessage{todo(5), notice(6)},
			applied: 4, todo: 5, listing: true},
		{name: "no notice in its log", by: writeRoot, log: []json.RawMessage{todo(7)}, applied: 6, todo: 7},
		{name: "no notice in its log, and the listing hands the todo over", by: writeRoot, log: []json.RawMessage{todo(7)},
			applied: 6, todo: 7, listing: true},
		{name: "its own backlog below the todo", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 3, person, "backlog", fields()), todo(4)}, applied: 3, todo: 4, resumes: true},
		{name: "a notice with no source below the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "a notice with no source above the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 4, todo: 5},
		{name: "a notice with no source below the todo, held by an issue of its own project", by: writeRoot,
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7},
		{name: "an applied hidden notice at 4 cannot date the own park at 6 before todo 5", by: writeChild,
			log:     []json.RawMessage{hidden(4), todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())},
			applied: 3, todo: 5, notice: 4},
		{name: "a named notice at 4 leaves the unknown own hold of park 6", by: writeChild,
			log:     []json.RawMessage{notice(4), todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())},
			applied: 3, todo: 5, notice: 4},
		{name: "no notice can date the own park at 6 before todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())}, applied: 3, todo: 5},
		{name: "an older own park does not hide the later own park at 6", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), hidden(4), todo(5),
				nativeStatusMove(writeChild, 6, daemon, "backlog", fields())}, applied: 3, todo: 5},
		{name: "the own park below todo ignores a later applied note", by: writeChild,
			log:     []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), todo(5), commentEvent(6)},
			applied: 6, todo: 5, resumes: true},
		{name: "the own park below todo ignores a cursor at the todo", by: writeChild,
			log:     []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), todo(5)},
			applied: 5, todo: 5, resumes: true},
		{name: "control the cursor stands before the todo", by: writeChild,
			log:     []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), todo(5)},
			applied: 4, todo: 5, resumes: true},
		{name: "control the own park already names its event below the todo", by: writeChild,
			log:     []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), todo(5), commentEvent(6)},
			applied: 6, known: 2, todo: 5, resumes: true},
		{name: "an own hold still reads the later label removal", by: writeChild,
			log: []json.RawMessage{todo(5), removedLabel(6)}, applied: 4, todo: 5},
		{name: "control a stored stop later than the log still holds", by: writeChild,
			log:     []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), todo(5)},
			applied: 4, known: 6, todo: 5},
		{name: "an own-key hidden notice at 6 is later than todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 3, todo: 5},
		{name: "an applied hidden notice at 6 is later than todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 3, todo: 5, notice: 6},
		{name: "an own-key named notice at 6 is later than todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), notice(6)}, applied: 3, todo: 5},
		{name: "an applied named notice at 6 is later than todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), notice(6)}, applied: 3, todo: 5, notice: 6},
		{name: "an applied named notice at 4 permits the later todo 5 without a later park", by: writeChild,
			log: []json.RawMessage{notice(4), todo(5)}, applied: 3, todo: 5, notice: 4, resumes: true},
		{name: "an applied hidden notice at 4 permits the later todo 5 without a later park", by: writeChild,
			log: []json.RawMessage{hidden(4), todo(5)}, applied: 3, todo: 5, notice: 4, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, tc.applied, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := heldBy(tc.by)(ctx, tx, records); err != nil {
					return err
				}
				if tc.known > 0 {
					_, err := records.HoldStopSeq(ctx, tx, writeChild, tc.by, tc.known)
					return err
				}
				return nil
			})
			r.held("before the delivered events", tc.by, tc.known)
			if tc.proof > 0 {
				hold, err := r.queue.existingHoldOf(t.Context(), writeChild)
				if err != nil || hold.by != tc.by || hold.seq != tc.proof {
					t.Fatalf("the unknown hold is proved as %+v (%v), want %s at %d", hold, err, tc.by, tc.proof)
				}
			}
			if tc.notice > 0 {
				r.notice(tc.notice)
			}
			if tc.listing {
				r.listing(tc.todo)
			} else {
				r.event("todo", tc.todo)
			}
			if tc.resumes {
				if tc.applied < tc.todo {
					r.resumed("after its todo, which its log proves later than every stop", tc.todo)
				} else if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || got.StopSeq != 0 ||
					got.LastDispatchSeq != tc.applied || got.Generation != 1 {
					t.Fatalf("the late todo left %+v, want its hold cleared without replaying an outdated status or lowering its cursor", got)
				}
				return
			}
			r.held("after its todo, which its log does not prove later than every stop", tc.by, tc.known)
		})
	}
}

func TestANativeSessionTodoKeepsTheAncestorStopThatReachedItsOwnPark(t *testing.T) {
	t.Parallel()
	const middle, grandchild = "CAPTURE-872", "CAPTURE-873"
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-parent"}
	for _, tc := range []struct {
		name       string
		source     string
		walk       bool
		descendant bool
	}{
		{name: "a named ancestor notice", source: "OTHER-1"},
		{name: "a hidden ancestor notice", source: writeChild},
		{name: "the own-project walk takes the notice fence first", source: middle, walk: true},
		{name: "a named notice reaches a parked intermediate", source: "OTHER-1", descendant: true},
		{name: "a hidden notice reaches a parked intermediate", source: writeChild, descendant: true},
		{name: "control no ancestor stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			if tc.walk {
				parent = middle
			}
			fields := func() map[string]any { return map[string]any{"parent": parent, "rank": "B", "labels": []string{}} }
			log := []json.RawMessage{nativeStatusMove(writeChild, 4, session, "backlog", fields())}
			if tc.source != "" {
				payload := map[string]any{"cause": "backlog"}
				if tc.source != writeChild {
					bySeq := int64(14)
					if tc.walk {
						bySeq = 5
					}
					payload["by"], payload["by_seq"] = tc.source, bySeq
				}
				log = append(log, issueEvent(writeChild, 6, intake.StopReachedEventType, person, payload))
			}
			log = append(log, nativeStatusMove(writeChild, 7, session, "todo", fields()),
				nativeStatusMove(writeChild, 8, person, "todo", fields()))
			r := newHeldChildRig(t, log, 3, nil)
			r.queue.ready = make(chan struct{})
			if tc.walk || tc.descendant {
				board := &nativeStopBoard{Client: r.w.dispatch, events: map[int64]json.RawMessage{
					1004: log[0], 1006: log[1], 1007: log[2], 1008: log[3],
				}, children: map[string][]dispatch.IssueSummary{}}
				if tc.walk {
					putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: middle, Tree: writeRoot, Project: "CAPTURE", Title: middle,
						Parent: record.ParentOf(writeRoot), Phase: phase.Implementing, Generation: 1, Status: "in_progress",
						DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
					child := *readIssue(t, r.w.pool, writeChild)
					child.Parent = record.ParentOf(middle)
					putOutboxIssue(t, r.w.pool, r.w.records, child)
					r.snaps.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: middle, TaskKey: "default/child"}
					board.events[1005] = nativeStatusMove(middle, 5, person, "backlog",
						map[string]any{"parent": writeRoot, "rank": "A", "labels": []string{}})
					board.children[middle] = []dispatch.IssueSummary{{Key: writeChild, Parent: record.ParentOf(middle), Status: "backlog"}}
				}
				if tc.descendant {
					putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: grandchild, Tree: writeRoot, Project: "CAPTURE", Title: grandchild,
						Parent: record.ParentOf(writeChild), Phase: phase.Implementing, Generation: 1, Status: "in_progress",
						DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
					board.children[writeChild] = []dispatch.IssueSummary{{Key: grandchild, Parent: record.ParentOf(writeChild), Status: "in_progress"}}
				}
				r.w.dispatch = board
			}
			r.event("backlog", 4)
			r.held("after the session's own park", writeChild, 4)
			if actor := backlogStopActor(t, r.w.pool, writeChild); actor != "session:ses-parent" {
				t.Fatalf("the session's park kept actor %q, want session:ses-parent", actor)
			}
			if tc.walk {
				snapshot := dispatch.WorkflowSnapshot{Issue: middle, Project: "CAPTURE", Open: true, Status: "backlog", Revision: 5,
					Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/middle"}}
				if _, err := r.queue.applyLifecycle(t.Context(), snapshot, nativeLifecycleHint(middle, 5)); err != nil {
					t.Fatal(err)
				}
				r.held("after the real own-project walk", writeChild, 4)
				seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					seen, err := records.StopsSeen(ctx, tx, writeChild)
					if err == nil && seen[middle].BySeq != 5 {
						t.Fatalf("the walk left fence %+v, want the middle issue's stop at 5 claimed on the child", seen)
					}
					return err
				})
				if actor := backlogStopActor(t, r.w.pool, writeChild); actor != "session:ses-parent" {
					t.Fatalf("the walk changed the earlier park's actor to %q before its notice arrived", actor)
				}
			}
			stopSeq := int64(4)
			if tc.source != "" {
				r.notice(6)
				r.notice(6)
				stopSeq = 6
			}
			r.held("after the ancestor stop or its control", writeChild, stopSeq)
			actor := backlogStopActor(t, r.w.pool, writeChild)
			switch {
			case tc.source != "" && actor != record.StopActorUnnamed:
				t.Errorf("the ancestor notice left actor %q, want no session's permission to clear the stop", actor)
			case tc.source == "" && actor != "session:ses-parent":
				t.Errorf("without an ancestor stop the park kept actor %q, want session:ses-parent", actor)
			}
			r.event("todo", 7)
			if tc.source == "" {
				if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 {
					t.Fatalf("the session's own todo without an ancestor stop left %+v, want its child resumed at generation 2", got)
				}
				return
			}
			r.held("after the session's todo at 7", writeChild, stopSeq)
			r.event("todo", 8)
			r.resumed("after the person's own todo at 8", 8)
			r.notice(6)
			r.resumed("after the ancestor notice was replayed below the readmission", 8)
			if tc.descendant {
				if got := readIssue(t, r.w.pool, grandchild); got.StoppedBy != writeChild || got.Generation != 1 {
					t.Fatalf("resuming the parked intermediate changed its descendant to %+v, want the original park retained", got)
				}
			}
		})
	}
}

func TestALateHiddenNoticeDoesNotShareTheManagingParentParksFence(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-parent"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	for _, hidden := range []bool{true, false} {
		name := "hidden notice keeps its own stop identity"
		if !hidden {
			name = "named-source control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			payload := map[string]any{"cause": "backlog"}
			by := writeChild
			if !hidden {
				by = "OTHER-1"
				payload["by"], payload["by_seq"] = by, 21
			}
			notice := issueEvent(writeChild, 2, intake.StopReachedEventType, person, payload)
			park := fields()
			park["status_role"] = "managing_parent"
			active := nativeStatusMove(writeChild, 3, session, "in_progress", fields())
			log := []json.RawMessage{notice, active, nativeStatusMove(writeChild, 4, session, "backlog", park),
				nativeStatusMove(writeChild, 5, session, "todo", fields())}
			r := newHeldChildRig(t, log, 1, nil)
			child := *readIssue(t, r.w.pool, writeChild)
			child.Phase, child.Status, child.DispatchStatus = phase.Implementing, "todo", "todo"
			putOutboxIssue(t, r.w.pool, r.w.records, child)
			r.listing(2)
			if got := readIssue(t, r.w.pool, writeChild); got.LastDispatchSeq != 2 || got.ReadmittedSeq != 0 || got.StoppedBy != "" {
				t.Fatalf("the listing did not pass the undelivered notice without a new run: %+v", got)
			}
			taken, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{intake.DispatchEventID(1002)})
			if err != nil || taken[intake.DispatchEventID(1002)] {
				t.Fatalf("the listing delivered notice 2: applied=%v, error=%v", taken, err)
			}
			fact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, active)
			if err != nil {
				t.Fatal(err)
			}
			applyFact(t, r.w.pool, "dispatch", intake.DispatchEventID(1003), fact, r.queue.lifecycleHandlers...)
			r.event("backlog", 4)
			seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				seen, err := records.StopsSeen(ctx, tx, writeChild)
				if err == nil && seen[writeChild].BySeq != 4 {
					t.Fatalf("the real managing-parent park did not claim its own fence at 4: %+v", seen)
				}
				return err
			})
			if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || got.ReadmittedSeq != 0 || got.LastDispatchSeq != 4 {
				t.Fatalf("the managing-parent park changed the recipient's own stop or run: %+v", got)
			}
			r.notice(2)
			r.held("after notice 2 first arrived behind the park's fence at 4", by, 2)
			if actor := backlogStopActor(t, r.w.pool, writeChild); actor != record.StopActorUnnamed {
				t.Fatalf("the late ancestor notice left actor %q, want no session's resume permission", actor)
			}
			r.event("todo", 5)
			r.held("after the managing session tried to resume the ancestor's stop", by, 2)
			seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				seen, err := records.StopsSeen(ctx, tx, writeChild)
				if err == nil && (seen[writeChild].BySeq != 4 || !hidden && seen[by].BySeq != 21) {
					t.Errorf("the late notice changed the park's fence or lost the named source's fence: %+v", seen)
				}
				return err
			})
		})
	}
}

func TestAManagingParentParkKeepsTheAncestorHoldSequence(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-parent"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	for _, hidden := range []bool{true, false} {
		name := "hidden ancestor stop"
		if !hidden {
			name = "named ancestor control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			payload := map[string]any{"cause": "backlog"}
			by := writeChild
			if !hidden {
				by = "OTHER-1"
				payload["by"], payload["by_seq"] = by, 21
			}
			park := fields()
			park["status_role"] = "managing_parent"
			log := []json.RawMessage{
				issueEvent(writeChild, 2, intake.StopReachedEventType, person, payload),
				nativeStatusMove(writeChild, 3, person, "todo", fields()),
				nativeStatusMove(writeChild, 5, session, "backlog", park),
			}
			r := newHeldChildRig(t, log, 1, nil)
			r.notice(2)
			r.held("after the ancestor notice at 2", by, 2)
			r.event("backlog", 5)
			r.held("after the managing-parent park at 5 arrived before todo 3", by, 2)
			r.event("todo", 3)
			if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || got.StopSeq != 0 ||
				got.LastDispatchSeq != 5 || got.Generation != 1 || got.ReadmittedSeq != 0 {
				t.Fatalf("todo 3 left %+v, want the ancestor hold cleared without replaying an already-read status or lowering cursor 5", got)
			}
		})
	}
}
