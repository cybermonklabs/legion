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
		name                  string
		by                    string
		log                   []json.RawMessage
		applied, todo, notice int64
		listing               bool
		resumes               bool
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
		{name: "a notice with no source below the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "a notice with no source above the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 4, todo: 5},
		{name: "a notice with no source below the todo, held by an issue of its own project", by: writeRoot,
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7},
		{name: "an applied hidden notice at 4 cannot date the own park at 6 before todo 5", by: writeChild,
			log: []json.RawMessage{hidden(4), todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())},
			applied: 3, todo: 5, notice: 4},
		{name: "a named notice at 4 leaves the unknown own hold of park 6", by: writeChild,
			log: []json.RawMessage{notice(4), todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())},
			applied: 3, todo: 5, notice: 4},
		{name: "no notice can date the own park at 6 before todo 5", by: writeChild,
			log: []json.RawMessage{todo(5), nativeStatusMove(writeChild, 6, daemon, "backlog", fields())}, applied: 3, todo: 5},
		{name: "an older own park does not hide the later own park at 6", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), hidden(4), todo(5),
				nativeStatusMove(writeChild, 6, daemon, "backlog", fields())}, applied: 3, todo: 5},
		{name: "an older own park does not lower the applied cursor at 6", by: writeChild,
			log: []json.RawMessage{nativeStatusMove(writeChild, 2, person, "backlog", fields()), hidden(4), todo(5)},
			applied: 6, todo: 5},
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
			r := newHeldChildRig(t, tc.log, tc.applied, heldBy(tc.by))
			r.held("as the hold stood before stop_seq", tc.by, 0)
			if tc.notice > 0 {
				r.notice(tc.notice)
			}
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

func TestANativeSessionTodoKeepsTheAncestorStopThatReachedItsOwnPark(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses-parent"}
	fields := func() map[string]any { return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}} }
	for _, tc := range []struct {
		name   string
		source string
		walk   bool
	}{
		{name: "a named ancestor notice", source: "OTHER-1"},
		{name: "a hidden ancestor notice", source: writeChild},
		{name: "control an own-project walk", walk: true},
		{name: "control no ancestor stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := []json.RawMessage{nativeStatusMove(writeChild, 4, session, "backlog", fields())}
			if tc.source != "" {
				payload := map[string]any{"cause": "backlog"}
				if tc.source != writeChild {
					payload["by"], payload["by_seq"] = tc.source, 14
				}
				log = append(log, issueEvent(writeChild, 6, intake.StopReachedEventType, person, payload))
			}
			log = append(log, nativeStatusMove(writeChild, 7, session, "todo", fields()),
				nativeStatusMove(writeChild, 8, person, "todo", fields()))
			r := newHeldChildRig(t, log, 3, nil)
			r.event("backlog", 4)
			r.held("after the session's own park", writeChild, 4)
			if actor := backlogStopActor(t, r.w.pool, writeChild); actor != "session:ses-parent" {
				t.Fatalf("the session's park kept actor %q, want session:ses-parent", actor)
			}
			stopSeq := int64(4)
			if tc.source != "" {
				r.notice(6)
				r.notice(6)
				stopSeq = 6
			} else if tc.walk {
				seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					_, err := records.MarkStoppedBy(ctx, tx, []string{writeChild}, writeRoot, "user:a-person")
					return err
				})
			}
			r.held("after the ancestor stop or its control", writeChild, stopSeq)
			actor := backlogStopActor(t, r.w.pool, writeChild)
			switch {
			case tc.source != "" && actor != record.StopActorUnnamed:
				t.Errorf("the ancestor notice left actor %q, want no session's permission to clear the stop", actor)
			case tc.walk && actor != "user:a-person":
				t.Errorf("the ancestor walk left actor %q, want user:a-person", actor)
			case tc.source == "" && !tc.walk && actor != "session:ses-parent":
				t.Errorf("without an ancestor stop the park kept actor %q, want session:ses-parent", actor)
			}
			r.event("todo", 7)
			if tc.source == "" && !tc.walk {
				if got := readIssue(t, r.w.pool, writeChild); got.StoppedBy != "" || !record.InWorkflow(*got) || got.Generation != 2 {
					t.Fatalf("the session's own todo without an ancestor stop left %+v, want its child resumed at generation 2", got)
				}
				return
			}
			r.held("after the session's todo at 7", writeChild, stopSeq)
			r.event("todo", 8)
			r.resumed("after the person's own todo at 8", 8)
			if tc.source != "" {
				r.notice(6)
				r.resumed("after the ancestor notice was replayed below the readmission", 8)
			}
		})
	}
}
