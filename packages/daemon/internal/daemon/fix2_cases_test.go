package daemon

// Scratch cases (INFRA-9179, DroppingRig3). Not for merge. A stopped root's person todo, delivered
// to the native issue worker with or without the reconcile's read of Dispatch before it (R36, spec
// v189 line 307). Self-contained: its stand-in takes the default plan write, as Dispatch does.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type fix2Dispatch struct {
	*droppingDispatch
	dispatch.TaskIssueClient
}

func (d *fix2Dispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, events)
}

func (d *fix2Dispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}

func (d *fix2Dispatch) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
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

func (*fix2Dispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (*fix2Dispatch) PutTaskPlan(_ context.Context, _, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{ID: id, Source: write.Source}, nil
}

func (r *issueReconcileRig) fix2Worker(t *testing.T) {
	t.Helper()
	w := r.w
	client := &fix2Dispatch{droppingDispatch: r.client}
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

func (r *issueReconcileRig) fix2Settle(t *testing.T) {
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
		if _, err := r.w.applyOwedAdmissionPass(ctx, fmt.Sprintf("fix2-cases:%d", owed), intake.OwedPass{Since: last.Began}); err != nil {
			t.Fatalf("settle task admission: %v", err)
		}
	}
}

func (r *issueReconcileRig) fix2Receive(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	spec := intake.ConsumerSpec{Project: r.w.dispatchProject, AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.w.prepareRepository, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the fix-2 cases' task issue receiver")}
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

func fix2Until(within time.Duration, done func() bool) {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) && !done() {
		time.Sleep(25 * time.Millisecond)
	}
}

func fix2Record(t *testing.T, rig *issueReconcileRig, key string) string {
	t.Helper()
	got := readIssue(t, rig.w.pool, key)
	if got == nil {
		return "no record"
	}
	return fmt.Sprintf("%v/%s gen %d dispatch %s@%d stoppedBy %q", got.Phase, got.Status, got.Generation, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy)
}

func TestFix2CasesAStoppedRootsPersonTodo(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	type laterEdit struct {
		name, changed string
		edit          func(*dispatch.IssueSummary)
		stopsAgain    bool
	}
	for _, later := range []laterEdit{
		{name: "a retitle", changed: "title", edit: func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }},
		{name: "a person's in_progress", changed: "status", edit: func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }},
		{name: "a person's backlog again", changed: "status", edit: backlog, stopsAgain: true},
	} {
		for _, readFirst := range []bool{false, true} {
			name := "the todo and " + later.name + ", events alone"
			if readFirst {
				name = "the todo and " + later.name + ", the reconcile's read first"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newIssueReconcileRig(t)
				rig.fix2Worker(t)
				rig.refresh(t)
				rig.fix2Receive(t, rig.client.move(t, reconcileRunning, "status", backlog))
				rig.fix2Settle(t)
				stopped := readIssue(t, rig.w.pool, reconcileRunning)
				t.Logf("CASE %s: after the backlog: %s", name, fix2Record(t, rig, reconcileRunning))
				if stopped == nil || stopped.StoppedBy != reconcileRunning {
					t.Fatalf("CASE premise: the person's backlog did not stop %s natively", reconcileRunning)
				}
				moved := rig.client.move(t, reconcileRunning, "status", todo)
				edited := rig.client.move(t, reconcileRunning, later.changed, later.edit)
				resumed := func() bool {
					got := readIssue(t, rig.w.pool, reconcileRunning)
					return got != nil && got.Generation == stopped.Generation+1
				}
				if readFirst {
					rig.w.wakeIssueReconcile(reconcileRunning)
					fix2Until(5*time.Second, resumed)
					rig.fix2Settle(t)
					t.Logf("CASE %s: after the read: %s", name, fix2Record(t, rig, reconcileRunning))
				}
				rig.fix2Receive(t, moved)
				rig.fix2Receive(t, edited)
				fix2Until(3*time.Second, resumed)
				rig.fix2Settle(t)
				got := readIssue(t, rig.w.pool, reconcileRunning)
				t.Logf("CASE %s: after the events: %s", name, fix2Record(t, rig, reconcileRunning))
				if later.stopsAgain {
					if got.StoppedBy != reconcileRunning || got.DispatchStatus != "backlog" {
						t.Errorf("CASE %s: native left %s, want it stopped by itself at Dispatch's backlog", name, fix2Record(t, rig, reconcileRunning))
					}
				} else if got.Generation != stopped.Generation+1 || got.StoppedBy != "" {
					t.Errorf("CASE %s: native left generation %d stopped by %q, want generation %d and no stop",
						name, got.Generation, got.StoppedBy, stopped.Generation+1)
				}
			})
		}
	}
}
