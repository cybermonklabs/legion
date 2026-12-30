package daemon

// Scratch control (INFRA-9179, DroppingRig3). Not for merge. A running root's link event, received
// by the native issue worker at the root's own revision, is applied from the workflow snapshot. The
// snapshot of the reconcile rig's running root shows no plan, so native custody writes the default
// plan (taskgraph.SelectDefault, selectDefaultTaskPlan, task_reconcile.go:2519). This control holds
// the stand-in's answer to that write as the one difference between its two cases.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type nonAckControlDispatch struct {
	*droppingDispatch
	dispatch.TaskIssueClient
	acceptPlans bool
	mu          sync.Mutex
	applies     int
	errs        map[string]int
	planWrites  int
}

func (d *nonAckControlDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, events)
}

func (d *nonAckControlDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.droppingDispatch.mu.Lock()
	defer d.droppingDispatch.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}

func (d *nonAckControlDispatch) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	d.droppingDispatch.mu.Lock()
	defer d.droppingDispatch.mu.Unlock()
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
	return snapshot, nil
}

func (*nonAckControlDispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (d *nonAckControlDispatch) PutTaskPlan(_ context.Context, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.planWrites++
	if !d.acceptPlans {
		return dispatch.WorkflowPlan{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the stand-in Dispatch selects no plan for " + issue}
	}
	return dispatch.WorkflowPlan{ID: id, Source: write.Source}, nil
}

func (d *nonAckControlDispatch) applied(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.applies++
	if err != nil {
		d.errs[err.Error()]++
	}
}

func (d *nonAckControlDispatch) counts(elapsed time.Duration) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("applies %d (%.0f per minute), plan writes %d, apply errors %v", d.applies, float64(d.applies)/elapsed.Minutes(), d.planWrites, d.errs)
}

func TestControlARunningRootsLinkEventIsAcknowledgedByTheNativeWorker(t *testing.T) {
	t.Parallel()
	for _, acceptPlans := range []bool{false, true} {
		name := "the stand-in refuses the default plan write"
		if acceptPlans {
			name = "the stand-in takes the default plan write"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			w := rig.w
			client := &nonAckControlDispatch{droppingDispatch: rig.client, acceptPlans: acceptPlans, errs: map[string]int{}}
			w.dispatch = client
			w.bootStore = openOutboxStore(t, w.pool)
			life, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			w.life = life
			w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				err := w.recordEventPriorities(ctx, snapshot, hint)
				if err == nil {
					err = w.applyTaskSnapshot(ctx, snapshot, client, nil)
				}
				client.applied(err)
				return err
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
			rig.refresh(t)

			ids := map[int64]int{}
			var idsMu sync.Mutex
			spec := intake.ConsumerSpec{Project: w.dispatchProject, AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
				Logger: w.log, PrepareRepository: w.prepareRepository,
				ReadDispatchEvent: func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
					idsMu.Lock()
					ids[id]++
					idsMu.Unlock()
					return rig.client.IssueEvent(ctx, key, id)
				},
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the control's task issue receiver")}
			w.taskIssues.configureIntake(&spec)
			consumers, err := intake.OpenConsumers(t.Context(), rig.stream, w.pool, spec)
			if err != nil {
				t.Fatalf("open the task issue receiver: %v", err)
			}
			defer consumers.Close()
			if err := consumers.StartDispatch(t.Context(), w.consumerHandlers()...); err != nil {
				t.Fatalf("start the task issue receiver: %v", err)
			}
			subject, envelope, eventID := rig.envelopeOf(t, rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8"))
			published := time.Now()
			ack, err := rig.stream.Publish(t.Context(), subject, envelope)
			if err != nil {
				t.Fatalf("publish %s: %v", eventID, err)
			}
			stream, err := rig.stream.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
			if err != nil {
				t.Fatalf("open the notification stream: %v", err)
			}
			state := ""
			deadline := time.Now().Add(30 * time.Second)
			acked := false
			for !acked && time.Now().Before(deadline) {
				consumer, err := stream.Consumer(t.Context(), "legion-go-"+w.dispatchProject+"-dispatch")
				if err == nil {
					info := consumer.CachedInfo()
					state = fmt.Sprintf("ack floor %d, ack pending %d, redelivered %d", info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered)
					acked = info.AckFloor.Stream >= ack.Sequence
				}
				if !acked {
					time.Sleep(25 * time.Millisecond)
				}
			}
			idsMu.Lock()
			read := fmt.Sprint(ids)
			idsMu.Unlock()
			elapsed := time.Since(published)
			t.Logf("CONTROL %s: %s acknowledged %v after %s; %s; event ids read %s; %s", name, eventID, acked,
				elapsed.Round(time.Millisecond), state, read, client.counts(elapsed))
			if !acked {
				t.Errorf("CONTROL %s: the receiver did not acknowledge %s, the running root's link event, within 30 s", name, eventID)
			}
		})
	}
}
