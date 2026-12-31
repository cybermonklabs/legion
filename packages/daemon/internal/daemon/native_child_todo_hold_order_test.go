package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
// event records it and resumes; a todo before it, or a log that shows none, leaves the hold. The
// listing hands the todo to the issue worker, which proves it the same way.
func TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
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
		{name: "a notice with no source below the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7, resumes: true},
		{name: "a notice with no source above the todo, held by an issue of another project", by: "OTHER-1",
			log: []json.RawMessage{todo(5), hidden(6)}, applied: 4, todo: 5},
		{name: "a notice with no source below the todo, held by an issue of its own project", by: writeRoot,
			log: []json.RawMessage{hidden(6), todo(7)}, applied: 6, todo: 7},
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

func TestASlottedChildReentersOnItsOwnTodoWhileWaitingOnALink(t *testing.T) {
	t.Parallel()
	const blocker = "CAPTURE-899"
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	fields := func() map[string]any {
		return map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{dispatch.LegionLabel}}
	}
	link := fields()
	link["blocked_by"], link["changed"] = []string{blocker}, []string{"blocked_by"}
	todo := fields()
	todo["blocked_by"] = []string{blocker}
	throughLink := []json.RawMessage{
		nativeStatusMove(writeChild, 6, person, "in_progress", fields()),
		nativeStatusMove(writeChild, 7, person, "in_progress", link),
		issueEvent(writeChild, 8, "issue.role_holders_changed", daemon, map[string]any{"holders": []any{}}),
	}
	const session = "ses-child-architect"
	for _, tc := range []struct {
		name               string
		readFirst          bool
		session            bool
		labelStop          bool
		dispatchInProgress bool
	}{
		{name: "listing first", readFirst: true},
		{name: "todo event first"},
		{name: "session todo listing first", session: true, readFirst: true},
		{name: "session todo event first", session: true},
		{name: "session todo listing first when Dispatch shows in progress", session: true, readFirst: true, dispatchInProgress: true},
		{name: "session todo event first when Dispatch shows in progress", session: true, dispatchInProgress: true},
		{name: "listing after the child's own stop", labelStop: true, readFirst: true},
		{name: "listing after the todo event and the child's own stop", labelStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actor := person
			if tc.session {
				actor = dispatch.Actor{Kind: "session", ID: session}
			}
			log := append(append([]json.RawMessage{}, throughLink...), nativeStatusMove(writeChild, 9, actor, "todo", todo))
			var revision int64 = 9
			if tc.labelStop {
				removed, added := fields(), fields()
				removed["labels"], removed["changed"], removed["legion_label_change"] = []string{}, []string{"labels"}, "removed"
				added["changed"], added["legion_label_change"] = []string{"labels"}, "added"
				log = append(log, nativeStatusMove(writeChild, 10, person, "todo", removed),
					nativeStatusMove(writeChild, 11, person, "todo", added))
				revision = 11
			}
			slot := record.Slot{Issue: writeChild, Index: 1, AdmittedAt: catchUpClock()}
			dispatchStatus := "todo"
			if tc.dispatchInProgress {
				dispatchStatus = "in_progress"
			}
			r := newHeldChildRig(t, log, 6, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := tx.Exec(ctx, `update issues set phase = 'admitted', issue_state = 'admitted',
					status = 'in_progress', dispatch_status = $2, handed_over = true where key = $1`, writeChild, dispatchStatus); err != nil {
					return err
				}
				if err := records.PutVisibleBlockers(ctx, tx, "CAPTURE", map[string]record.VisibleBlockers{
					writeChild: {Revision: 7, Keys: []string{blocker}},
				}); err != nil {
					return err
				}
				return records.PutSlot(ctx, tx, slot)
			})
			if tc.session {
				token, err := claim.NewToken("capture", writeChild, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				seedSessionClaim(t, r.w.pool, string(token), "capture", writeRoot, writeChild, session)
			}
			r.snaps.snapshot.Parent, r.snaps.snapshot.Labeled = nil, true
			r.snaps.snapshot.Admission.BlockedBy = []string{blocker}
			r.w.admission.UseTaskAdmission(func(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
				if issue == writeChild {
					return dispatch.WorkflowSnapshot{}, &dispatch.TransientError{Err: context.DeadlineExceeded}
				}
				return dispatch.WorkflowSnapshot{Issue: issue, Project: "CAPTURE", Open: true, Status: "in_progress", Revision: 1,
					Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
			}, func(string) {})
			listed := func() {
				t.Helper()
				r.snaps.at("todo", revision)
				summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo",
					Rank: "B", Parent: new(writeRoot), HandedOver: true, BlockedBy: []string{blocker}, LastSeq: revision}
				if err := r.w.reconcileTaskAdmission(t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
					t.Fatalf("list the slotted child at its todo: %v", err)
				}
				if _, err := r.w.applyOwedAdmissionPass(t.Context(), "slotted-child-todo-listing", intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatalf("apply the retained listing at its todo: %v", err)
				}
				testwait.Eventually(t, "the issue worker applies events the listing handed it", func() bool {
					r.queue.mu.Lock()
					defer r.queue.mu.Unlock()
					return len(r.queue.issues) == 0
				})
			}
			r.snaps.at("in_progress", 7)
			if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1007, Revision: 7}); err != nil {
				t.Fatalf("apply the blocker link: %v", err)
			}
			r.snaps.at("todo", 9)
			if err := r.queue.reconcile(t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.role_holders_changed", Event: 1008, Revision: 8}); err != nil {
				t.Fatalf("read the role holders just before todo: %v", err)
			}
			before := readIssue(t, r.w.pool, writeChild)
			if before.Status != "in_progress" || before.DispatchStatus != dispatchStatus || before.LastDispatchSeq >= 9 ||
				before.Generation != 1 || before.Tree != writeRoot || before.StoppedBy != "" || before.StopSeq != 0 {
				t.Fatalf("child before processing todo: status=%s dispatch=%s cursor=%d generation=%d tree=%s stop=%q/%d",
					before.Status, before.DispatchStatus, before.LastDispatchSeq, before.Generation, before.Tree, before.StoppedBy, before.StopSeq)
			}
			deliver := func() {
				t.Helper()
				if err := r.queue.reconcile(t.Context(), nativeLifecycleHint(writeChild, 9)); err != nil {
					t.Fatalf("apply the stored todo: %v", err)
				}
			}
			check := func(when string) {
				after := readIssue(t, r.w.pool, writeChild)
				switch {
				case tc.labelStop:
					if after.StoppedBy != writeChild || after.StopSeq != 10 || after.Generation != 2 {
						t.Fatalf("%s, after label removal at 10: cursor=%d generation=%d stop=%q/%d; want generation 2 held by its own stop at 10",
							when, after.LastDispatchSeq, after.Generation, after.StoppedBy, after.StopSeq)
					}
				case tc.session:
					if after.Generation != 1 || after.ReadmittedSeq != 0 || after.Status != "in_progress" || after.Tree != writeRoot {
						t.Fatalf("%s, after a session's todo: cursor=%d generation=%d readmitted=%d status=%s tree=%s; want to keep the first run",
							when, after.LastDispatchSeq, after.Generation, after.ReadmittedSeq, after.Status, after.Tree)
					}
				default:
					if after.Generation != 2 || after.ReadmittedSeq != 9 || after.Tree != writeRoot || after.Status != "todo" ||
						after.StoppedBy != "" || after.StopSeq != 0 {
						t.Fatalf("%s, child after todo: status=%s dispatch=%s cursor=%d todo=%d generation=%d readmitted=%d tree=%s stop=%q/%d; want generation 2 in the parent tree at todo 9 with no hold",
							when, after.Status, after.DispatchStatus, after.LastDispatchSeq, after.TodoMoveSeq, after.Generation,
							after.ReadmittedSeq, after.Tree, after.StoppedBy, after.StopSeq)
					}
				}
			}
			if tc.readFirst {
				listed()
				check("after the listing")
				deliver()
			} else {
				deliver()
				if !tc.labelStop {
					check("after the event")
				}
				listed()
			}
			check("after both inputs")
			if tc.labelStop {
				return
			}
			if !tc.session {
				kept := keptBlockers(t, r.w.pool, "CAPTURE")[writeChild]
				if kept.Revision != 9 || len(kept.Keys) != 1 || kept.Keys[0] != blocker {
					t.Fatalf("blockers after the child's todo = %+v, want Dispatch's answer at 9 naming %s", kept, blocker)
				}
			}
			seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				slots, err := records.Slots(ctx, tx)
				if err != nil {
					return err
				}
				for _, kept := range slots {
					if kept.Issue == slot.Issue && kept.Index == slot.Index && kept.AdmittedAt.Equal(slot.AdmittedAt) {
						return nil
					}
				}
				t.Errorf("slots after the child's todo = %+v, want the child's original slot %+v", slots, slot)
				return nil
			})
		})
	}
}

func TestAnEligibilityNoticeClearsASlottedRootsKeptBlocker(t *testing.T) {
	t.Parallel()
	w, client, _ := writeBoard(t, "todo", 1, nil, nil)
	w.bootStore = openOutboxStore(t, w.pool)
	w.dispatch = heldChildLog{client}
	event := issueEvent(writeRoot, 2, "issue.eligibility_changed", dispatch.Actor{Kind: "system", ID: "issue-eligibility"},
		map[string]any{"key": writeRoot, "eligible": true, "unmet_blockers": []string{}})
	client.logs[writeRoot] = []json.RawMessage{event}
	client.issues = map[string]dispatch.Issue{
		writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress", HandedOver: true,
			Rank: "A", ResolvedRepo: "acme/widgets", BlockedBy: []string{writeTodo}, LastSeq: 2},
	}
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutVisibleBlockers(ctx, tx, "CAPTURE", map[string]record.VisibleBlockers{
			writeRoot: {Revision: 1, Keys: []string{writeTodo}, ClosedWithoutDelivery: []string{writeTodo}},
		})
	})
	plans := &heldChildPlans{heldChildSnapshots: &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{
		Issue: writeRoot, Project: "CAPTURE", Status: "in_progress", Open: true, Labeled: true, Revision: 2,
		Plan: &dispatch.WorkflowPlan{Generation: 1, Source: "default"}, Admission: dispatch.WorkflowAdmission{Eligible: true},
	}}}
	queue, err := newTaskIssueQueue(w, plans, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, plans, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues, w.life = queue, t.Context()
	w.admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{}, &dispatch.TransientError{Err: context.DeadlineExceeded}
	}, w.wakeIssueReconcile)
	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: writeRoot, Kind: "issue.eligibility_changed", Event: 1002, Revision: 2}); err != nil {
		t.Fatalf("apply the eligibility notice of %s: %v", writeRoot, err)
	}
	if !w.owesIssueReconcile() {
		t.Fatal("the eligibility notice left no admission refresh owed")
	}
	w.reconcileOwed(t.Context())
	got, kept := keptBlockers(t, w.pool, "CAPTURE")[writeRoot]
	if !kept || got.Revision != 2 || len(got.Keys) != 0 || len(got.ClosedWithoutDelivery) != 0 {
		t.Fatalf("kept Dispatch blockers of %s after its eligibility notice = %+v, present=%t; want a kept empty answer at revision 2", writeRoot, got, kept)
	}
}

func TestAStoppedRootTakesItsTodoBeforeAListingPassesIt(t *testing.T) {
	t.Parallel()
	const root, blocker = nativeReadmitKey, "LEGION-209"
	for _, input := range []string{"listing after the stop", "listing retained before the stop", "role-holder event after the stop"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			log := []json.RawMessage{
				nativeStatusMove(root, 2, nativeReadmitPerson, "backlog", nil),
				nativeStatusMove(root, 3, nativeReadmitPerson, "todo", map[string]any{"blocked_by": []string{blocker}}),
				nativeReadmitNote(4),
				issueEvent(root, 5, "issue.role_holders_changed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)},
					map[string]any{"holders": []any{}}),
			}
			r := newNativeReadmitRig(t, log, nil)
			r.w.dispatch = heldChildLog{r.client}
			r.client.issues = map[string]dispatch.Issue{
				root: {Key: root, Project: "LEGION", Status: "todo", HandedOver: true, LastSeq: 5, BlockedBy: []string{blocker}},
			}
			shown := &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{
				Issue: root, Project: "LEGION", Open: true, Status: "todo", Labeled: true, Revision: 5,
				Admission: dispatch.WorkflowAdmission{BlockedBy: []string{blocker}},
			}}
			r.queue.client = shown
			applied := make(chan struct{}, 1)
			r.queue.apply = func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error {
				applied <- struct{}{}
				return nil
			}
			r.w.admission.UseTaskAdmission(shown.WorkflowSnapshot, r.w.wakeIssueReconcile)
			ready := make(chan struct{})
			r.queue.ready = ready
			if input == "listing retained before the stop" {
				listed := []dispatch.IssueSummary{summaryOf(r.client.issues[root])}
				if err := r.w.reconcileTaskAdmission(t.Context(), listed, false); err != nil {
					t.Fatalf("retain the listing before the root takes its backlog: %v", err)
				}
			}
			seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := tx.Exec(ctx, `update issues set status = 'backlog', dispatch_status = 'backlog', last_dispatch_seq = 2
					where key = $1`, root); err != nil {
					return err
				}
				if _, err := records.MarkStopped(ctx, tx, []string{root}, root); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(ctx, tx, root, root, 2)
				return err
			})
			if input == "role-holder event after the stop" {
				hint := intake.IssueHint{Issue: root, Kind: "issue.role_holders_changed", Event: 1005, Revision: 5}
				if err := r.queue.reconcile(t.Context(), hint); err != nil {
					t.Fatalf("reconcile the root after the role-holder event: %v", err)
				}
			} else {
				if input == "listing retained before the stop" {
					if _, err := r.w.applyOwedAdmissionPass(t.Context(), "retained-before-stop", intake.OwedPass{Since: time.Now()}); err != nil {
						t.Fatalf("settle the retained listing after the root takes its backlog: %v", err)
					}
				}
				r.list()
				if got := r.issue(); got.LastDispatchSeq != 2 || got.Generation != 1 || got.StoppedBy != root {
					t.Fatalf("the listing passed the stopped root's unprocessed todo: cursor=%d generation=%d stop=%q; want the stop at 2 until the worker takes todo 3",
						got.LastDispatchSeq, got.Generation, got.StoppedBy)
				}
				close(ready)
			}
			testwait.Eventually(t, "the issue worker completes the root's replay", func() bool {
				select {
				case <-applied:
					return true
				default:
					return false
				}
			})
			if got := r.issue(); got.Generation != 2 || got.ReadmittedSeq != 3 || got.StoppedBy != "" {
				t.Fatalf("the root after replaying its todo: generation=%d readmitted=%d stop=%q; want generation 2 at todo 3 without a stop",
					got.Generation, got.ReadmittedSeq, got.StoppedBy)
			}
		})
	}
}
