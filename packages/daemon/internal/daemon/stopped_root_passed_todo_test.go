package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// passedTodoDispatch is the dropping rig's Dispatch for the native issue worker: it answers the
// worker's workflow snapshot from the listed row and the issue's event log, and takes the default
// plan write, as Dispatch does.
type passedTodoDispatch struct {
	*droppingDispatch
	dispatch.TaskIssueClient
}

func (d *passedTodoDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, events)
}

func (d *passedTodoDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}

func (d *passedTodoDispatch) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := d.listed[at]
	open := summary.Status != record.DoneStatus
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Revision: summary.LastSeq, Open: open, Status: summary.Status,
		Labeled: summary.HandedOver, Admission: dispatch.WorkflowAdmission{Rank: &summary.Rank,
			Eligible: open && summary.HandedOver && !dispatch.Parked(summary.Status) && summary.Status != "triage"}}
	if summary.Parent != nil {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: *summary.Parent}
	}
	for _, raw := range slices.Backward(d.logs[key]) {
		change, err := intake.StatusChangeOf(raw)
		if err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		if !change.Changed || change.Seq > summary.LastSeq {
			continue
		}
		var event struct {
			ID int64     `json:"id"`
			At time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		status := dispatch.WorkflowStatus{Value: summary.Status, IssueRevision: summary.LastSeq,
			Changed: &dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: change.Seq, At: event.At, Actor: change.Actor}}
		if change.StatusRole != "" {
			status.WriterRole = new(string(change.StatusRole))
		}
		snapshot.People = &dispatch.WorkflowPeople{Status: status}
		break
	}
	return snapshot, nil
}

func (*passedTodoDispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (*passedTodoDispatch) PutTaskPlan(_ context.Context, _, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{ID: id, Source: write.Source}, nil
}

// usePassedTodoWorker puts the rig's project under native custody: the issue worker applies each
// task issue event, and admission reads task admission from the worker's Dispatch.
func (r *issueReconcileRig) usePassedTodoWorker(t *testing.T) {
	t.Helper()
	w := r.w
	client := &passedTodoDispatch{droppingDispatch: r.client}
	w.dispatch = client
	w.bootStore = openOutboxStore(t, w.pool)
	life, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	w.life = life
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if err := w.recordEventPriorities(ctx, snapshot, hint); err != nil {
			return err
		}
		return w.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	queue.life, queue.lifecycleHandlers = life, w.handlers
	w.taskIssues = queue
	w.admission.UseTaskReader(w.readAdmittedTask)
	w.admission.UseTaskAdmission(client.WorkflowSnapshot, w.wakeIssueReconcile)
	w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
}

// settlePassedTodo runs the admission passes the applied facts owe.
func (r *issueReconcileRig) settlePassedTodo(t *testing.T) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	for passes := 0; ; passes++ {
		owed, paid, last := r.w.admission.OwedPasses()
		if owed <= paid {
			return
		}
		if passes == 3 {
			t.Fatalf("task admission did not settle: owed %d, paid %d", owed, paid)
		}
		if _, err := r.w.applyOwedAdmissionPass(ctx, fmt.Sprintf("passed-todo:%d", owed), intake.OwedPass{Since: last.Began}); err != nil {
			t.Fatalf("settle task admission: %v", err)
		}
	}
}

// receivePassedTodo delivers event through the daemon's own Dispatch consumer to the issue worker.
func (r *issueReconcileRig) receivePassedTodo(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	spec := intake.ConsumerSpec{Project: r.w.dispatchProject, AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.w.prepareRepository, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the passed todo's task issue receiver")}
	r.w.taskIssues.configureIntake(&spec)
	consumers, err := intake.OpenConsumers(t.Context(), r.stream, r.w.pool, spec)
	if err != nil {
		t.Fatalf("open the task issue receiver: %v", err)
	}
	defer consumers.Close()
	if err := consumers.StartDispatch(t.Context(), r.w.consumerHandlers()...); err != nil {
		t.Fatalf("start the task issue receiver: %v", err)
	}
	subject, envelope, eventID := r.envelopeOf(t, event)
	ack, err := r.stream.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
	dispatchHandled(t, r.stream, r.w.dispatchProject, ack.Sequence)
}

func passedTodoUntil(within time.Duration, done func() bool) {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) && !done() {
		time.Sleep(25 * time.Millisecond)
	}
}

func passedTodoRecord(t *testing.T, rig *issueReconcileRig, key string) string {
	t.Helper()
	got := readIssue(t, rig.w.pool, key)
	if got == nil {
		return "no record"
	}
	return fmt.Sprintf("%v/%s generation %d, Dispatch's %s at %d, title %q, stopped by %q", got.Phase, got.Status, got.Generation,
		got.DispatchStatus, got.LastDispatchSeq, got.Title, got.StoppedBy)
}

// TestAPersonsTodoResumesAStoppedRootTheReadPassed: a person's backlog stops a running root natively.
// The person then moves it back to todo, and makes one later edit. The issue worker takes both
// events, with or without the issue reconcile's read of Dispatch before them. A stopped root resumes
// on a person's todo move (spec INFRA-3570 v193 R36, line 307), whether or not the read already
// recorded the todo; it keeps the facts Dispatch recorded after the move (R53, line 429); and a
// person's backlog after the todo leaves it stopped at that backlog.
func TestAPersonsTodoResumesAStoppedRootTheReadPassed(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	const retitled = "retitled in Dispatch"
	pull := linkedPull{Repo: "acme/widgets", Number: 8}
	for _, later := range []struct {
		name, changed string
		edit          func(*dispatch.IssueSummary)
		title, link   string
		stopsAgain    bool
	}{
		{name: "a retitle", changed: "title", edit: func(summary *dispatch.IssueSummary) { summary.Title = retitled }, title: retitled},
		// The link is read first only: the case is a link the read gave the stopped root after the
		// move, which the todo's apply at the record's sequence keeps.
		{name: "a link", link: "https://github.com/acme/widgets/pull/8"},
		{name: "a person's in_progress", changed: "status", edit: func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }},
		{name: "a person's backlog again", changed: "status", edit: backlog, stopsAgain: true},
	} {
		// The retitle and the link leave Dispatch's row at todo, which the read records on the stopped
		// root before the todo's own event arrives.
		keepsTodo := later.title != "" || later.link != ""
		keeps := func(got *record.Issue, links []linkedPull) bool {
			return (later.title == "" || got.Title == later.title) && (later.link == "" || slices.Equal(links, []linkedPull{pull}))
		}
		for _, readFirst := range []bool{false, true} {
			if later.link != "" && !readFirst {
				continue
			}
			name := "the todo and " + later.name + ", events alone"
			if readFirst {
				name = "the todo and " + later.name + ", the reconcile's read first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newIssueReconcileRig(t)
				rig.usePassedTodoWorker(t)
				rig.refresh(t)
				rig.receivePassedTodo(t, rig.client.move(t, reconcileRunning, "status", backlog))
				rig.settlePassedTodo(t)
				stopped := readIssue(t, rig.w.pool, reconcileRunning)
				if stopped == nil || stopped.StoppedBy != reconcileRunning {
					t.Fatalf("premise: the person's backlog left %s, want it stopped by itself natively", passedTodoRecord(t, rig, reconcileRunning))
				}
				moved := rig.client.move(t, reconcileRunning, "status", todo)
				var edited intake.DispatchIssue
				if later.link != "" {
					edited = rig.client.linkPullRequest(t, reconcileRunning, later.link)
				} else {
					edited = rig.client.move(t, reconcileRunning, later.changed, later.edit)
				}
				resumed := func() bool {
					got := readIssue(t, rig.w.pool, reconcileRunning)
					return got != nil && got.Generation == stopped.Generation+1
				}
				if readFirst {
					// The issue reconcile's read of this issue, as its wake runs it (reconcileOwed).
					rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
					rig.settlePassedTodo(t)
					if later.link != "" {
						// The links of Dispatch's row the read recorded, written as TakeRead writes them at the
						// record's sequence.
						row, err := rig.client.IssueRow(t.Context(), reconcileRunning)
						if err != nil {
							t.Fatal(err)
						}
						if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
							return rig.w.engine.TakeRead(ctx, tx, intake.ObservedIssue(row))
						}); err != nil {
							t.Fatalf("take the links of the read: %v", err)
						}
					}
					got := readIssue(t, rig.w.pool, reconcileRunning)
					t.Logf("after the read: %s", passedTodoRecord(t, rig, reconcileRunning))
					if keepsTodo && (got == nil || got.LastDispatchSeq != edited.Seq || got.DispatchStatus != "todo" || got.StoppedBy == "" ||
						!keeps(got, linksOf(t, rig, reconcileRunning))) {
						t.Fatalf("premise: the reconcile's read left %s with links %+v, want Dispatch's todo at %d and the row's facts recorded on the stopped root",
							passedTodoRecord(t, rig, reconcileRunning), linksOf(t, rig, reconcileRunning), edited.Seq)
					}
				}
				rig.receivePassedTodo(t, moved)
				if readFirst && keepsTodo {
					// The todo's own apply re-admits the root the read passed, and the re-admission keeps the
					// facts the read recorded after the move, before any later pass reads Dispatch again.
					passedTodoUntil(3*time.Second, resumed)
					t.Logf("after the todo: %s with links %+v", passedTodoRecord(t, rig, reconcileRunning), linksOf(t, rig, reconcileRunning))
					if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.Generation != stopped.Generation+1 || !keeps(got, linksOf(t, rig, reconcileRunning)) {
						t.Errorf("%s: the todo re-admitted %s with links %+v, want generation %d with the facts Dispatch recorded after the todo (R53)",
							name, passedTodoRecord(t, rig, reconcileRunning), linksOf(t, rig, reconcileRunning), stopped.Generation+1)
					}
				}
				rig.receivePassedTodo(t, edited)
				passedTodoUntil(3*time.Second, resumed)
				rig.settlePassedTodo(t)
				got := readIssue(t, rig.w.pool, reconcileRunning)
				t.Logf("after the events: %s", passedTodoRecord(t, rig, reconcileRunning))
				switch {
				case later.stopsAgain:
					if got.StoppedBy != reconcileRunning || got.DispatchStatus != "backlog" {
						t.Errorf("%s left %s, want it stopped by itself at Dispatch's backlog", name, passedTodoRecord(t, rig, reconcileRunning))
					}
				case got.Generation != stopped.Generation+1 || got.StoppedBy != "":
					t.Errorf("%s left %s, want generation %d and no stop: a stopped root resumes on a person's todo move (R36)",
						name, passedTodoRecord(t, rig, reconcileRunning), stopped.Generation+1)
				case !keeps(got, linksOf(t, rig, reconcileRunning)):
					t.Errorf("%s left %s with links %+v, want the facts Dispatch recorded after the todo (R53)", name,
						passedTodoRecord(t, rig, reconcileRunning), linksOf(t, rig, reconcileRunning))
				}
			})
		}
	}
}
