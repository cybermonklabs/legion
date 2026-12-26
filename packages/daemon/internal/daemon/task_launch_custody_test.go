package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const custodyTestIssue = "LEGION-209"
const custodyTestAttempt = "a73401a7-e801-46bd-b838-598b80b0cae1"

func taskCustodyTestStore(t *testing.T) *store.Store {
	t.Helper()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Build the fixture', 'implementing', 1, 'in_progress', 'A', 1)`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestFoldCleanupWaitsForALiveTaskAndAccountsForTheGoneLocator(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	lifecycle, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, r, lifecycle.Epoch, "fold-outbox-worker")
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	id := claim.TaskLaunch{Issue: custodyTestIssue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, id, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	held := machine.View().Claim
	if held.Locator == nil {
		t.Fatalf("the registered worker %s has no locator", worker)
	}
	if err := st.BindTaskProcess(ctx, launch, held.Generation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, held.Session); err != nil {
		t.Fatal(err)
	}

	var woken []string
	runner := &outbox{supervisor: r.sup, wakeFoldTasks: func(issue string) { woken = append(woken, issue) }}
	if err := runner.waitForFoldTaskRelease(ctx, custodyTestIssue); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("fold cleanup with a live process answered %v, want a wait", err)
	}
	if !reflect.DeepEqual(woken, []string{custodyTestIssue}) || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("live custody woke %v and made %d stops, want reconciliation of the owning issue and no stop", woken, len(r.rt.CallsOf("Stop")))
	}

	if err := r.rt.Stop(ctx, *held.Locator); err != nil {
		t.Fatal(err)
	}
	stillOwed, err := st.ReadTaskLaunch(ctx, id, take.TeamRun)
	if err != nil || stillOwed.EndedAt != nil {
		t.Fatalf("the gone process's local launch is %+v, error %v, want no end yet", stillOwed, err)
	}
	if err := runner.waitForFoldTaskRelease(ctx, custodyTestIssue); err != nil {
		t.Fatalf("fold cleanup with an observed gone process answered %v, want the old custody settled", err)
	}
	ended, err := st.ReadTaskLaunch(ctx, id, take.TeamRun)
	if err != nil || ended.EndedAt == nil || ended.TaskLaunchProof != stillOwed.TaskLaunchProof ||
		!reflect.DeepEqual(ended.ProcessLocator, held.Locator) || len(woken) != 1 || len(r.rt.CallsOf("Stop")) != 1 {
		t.Fatalf("fold cleanup changed the binding or tried to stop the absent process: launch %+v, error %v, wakes %v, stops %d",
			ended, err, woken, len(r.rt.CallsOf("Stop")))
	}
	assertExecutionCount(t, st, 1)
}

type lostTakeResponse struct {
	http.RoundTripper
	lost bool
}

func (tr *lostTakeResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := tr.RoundTripper.RoundTrip(req)
	if err != nil || tr.lost || res.StatusCode != http.StatusOK {
		return res, err
	}
	tr.lost = true
	res.Body.Close()
	return nil, io.ErrUnexpectedEOF
}

func TestTaskLaunchRecoversCommittedTakeWhenTheReplyIsLost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	var mu sync.Mutex
	var takes []dispatch.TaskTake
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-209/tasks/build/take" {
			http.NotFound(w, r)
			return
		}
		var take dispatch.TaskTake
		if err := json.NewDecoder(r.Body).Decode(&take); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		takes = append(takes, take)
		if !reflect.DeepEqual(take, takes[0]) || take.ReadinessRevision != 7 || take.RequestID == "" || take.DependencyInputs != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(dispatch.TaskGrant{Task: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt})
	}))
	t.Cleanup(s.Close)
	client := dispatch.New(s.URL, 1, &lostTakeResponse{RoundTripper: s.Client().Transport})
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	ready := dispatch.WorkflowTaskSlot{Key: "build", Ready: true, ReadinessRevision: 7}
	if err := w.launchSelectedTask(ctx, snapshot, ready); err == nil {
		t.Fatal("the committed take's response was delivered")
	}
	pending, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 7)
	if err != nil || pending.Attempt != "" {
		t.Fatalf("durable take after the reply loss = %+v, %v", pending, err)
	}
	restarted := &workflowRuntime{bootStore: st, dispatch: dispatch.New(s.URL, 1, s.Client().Transport), dispatchProject: "LEGION", projectID: "legion"}
	held := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: pending.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 8, LaunchReady: true}
	if err := restarted.launchSelectedTask(ctx, snapshot, held); err != nil {
		t.Fatal(err)
	}
	saved, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 7)
	if err != nil || saved.Attempt != custodyTestAttempt || saved.RequestID != pending.RequestID {
		t.Fatalf("replayed committed take = %+v, %v, want the original attempt and request", saved, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(takes) != 2 || !reflect.DeepEqual(takes[0], takes[1]) {
		t.Fatalf("Dispatch received takes %+v, want the same saved take twice", takes)
	}
}

func TestTaskLaunchDoesNotSpawnUntilDispatchConfirms(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if launches := r.rt.CallsOf("Spawn"); len(launches) != 0 {
		t.Fatalf("the refused confirmation started %d processes", len(launches))
	}
	saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || saved.BindingID == "" || client.confirmations != 0 || saved.ProcessGeneration != 0 {
		t.Fatalf("custody after refused confirmation = %+v, %t, %v, want the original reservation without a process or confirmation", saved, found, err)
	}
	client.acceptedRevision = 7
	slot.ReadinessRevision = 7
	confirmed, err := client.ConfirmTaskLaunch(ctx, saved.Issue, saved.Attempt, saved.Launch,
		report.Binding{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ReadinessRevision: slot.ReadinessRevision,
			Repository: "acme/widgets", Revision: "afc27ea4919b09d87d4eded8c9fd40ff2636f666"})
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: saved.Launch, Placement: confirmed.Placement}}
	restarted := newIssueRig(t)
	restarted.sup.store, restarted.sup.deps.Store = st, st
	restarted.sup.deps.Specs = custodyPlacementSpecs{}
	w.outbox.supervisor = restarted.sup
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if launches := restarted.rt.CallsOf("Spawn"); len(launches) != 1 || launches[0].Spec.ReviewHead != "afc27ea4919b09d87d4eded8c9fd40ff2636f666" {
		t.Fatalf("after the daemon restarted, launches = %+v, want one using Dispatch's exact recorded revision", launches)
	}
	admitted, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || admitted.BindingID != saved.BindingID || admitted.ProcessGeneration == 0 {
		t.Fatalf("custody after confirmed launch = %+v, %t, %v, want the same binding with a real process", admitted, found, err)
	}
}

func TestTaskReleaseClosesBeforeStopAndStaysClosedAfterDurableEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskReleaseTestClient{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		store:                      st, runtime: r.rt,
	}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	initial, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || initial.ProcessGeneration == 0 || initial.ProcessLocator == nil {
		t.Fatalf("initial exact launch = %+v, found %t, %v", initial, found, err)
	}
	r.rt.HoldStop(func(loc runtime.Locator) {
		if client.closed == nil || loc.Claim != initial.Claim || loc.Incarnation != initial.ProcessLocator.Incarnation {
			t.Errorf("stop = %s at %q, closed %t, want %s at %q after closing custody",
				loc.Claim, loc.Incarnation, client.closed != nil, initial.Claim, initial.ProcessLocator.Incarnation)
		}
	})
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err == nil || client.opened || client.closed == nil {
		t.Fatalf("release while the process end is unknown = %v, closed %v, opened %v", err, client.closed != nil, client.opened)
	}
	if stopped := r.rt.CallsOf("Stop"); len(stopped) != 1 {
		t.Fatalf("release made %d stop requests, want one before the uncertain probe", len(stopped))
	}
	slot.ClosedAt, slot.ReleaseID = client.closed, custodyTestRelease
	if ended, err := w.closedTaskGrantEnded(ctx, snapshot, slot); err != nil || ended {
		t.Fatalf("an uncertain process end let the issue resume: ended %t, %v", ended, err)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	w = &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("observe the stopped process after restart: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.TaskLaunch != initial.TaskLaunch || launch.BindingID != initial.BindingID ||
		launch.ProcessGeneration != initial.ProcessGeneration || launch.EndedAt == nil {
		t.Fatalf("the closed task's exact launch did not record its observed process end: %+v, found %t, %v", launch, found, err)
	}
	if ended, err := w.closedTaskGrantEnded(ctx, snapshot, slot); err != nil || !ended {
		t.Fatalf("the exact durable end did not let the issue resume: ended %t, %v", ended, err)
	}
	if client.opened {
		t.Fatal("ordinary reconciliation opened the task after recording its process end without an authorized Open")
	}
}

type taskReleaseTestClient struct {
	taskConfirmationTestClient
	store   *store.Store
	runtime *fake.Runtime
	closed  *time.Time
	opened  bool
}

const custodyTestRelease = "fda2cdc3-c540-4f30-bc4a-b55db73bf40c"

func (c *taskReleaseTestClient) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != "build" || input.TeamRun != c.team || input.Attempt != custodyTestAttempt {
		return dispatch.TaskRelease{}, errors.New("wrong custody requested for release")
	}
	if c.closed == nil {
		if stopped := c.runtime.CallsOf("Stop"); len(stopped) != 0 {
			return dispatch.TaskRelease{}, errors.New("the daemon stopped the process before asking Dispatch to close custody")
		}
		closed := time.Now()
		c.closed = &closed
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: custodyTestRelease, ClosedAt: c.closed,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}}, nil
}

func (c *taskReleaseTestClient) OpenTaskRelease(ctx context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != "build" || input.TeamRun != c.team ||
		input.ReleaseID != custodyTestRelease || len(input.Ended) != 1 {
		return dispatch.TaskRelease{}, errors.New("the release has no exact proof for the confirmed launch")
	}
	launch, found, err := c.store.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
	if err != nil || !found || launch.EndedAt == nil {
		return dispatch.TaskRelease{}, errors.New("the daemon opened custody before the process end was durable")
	}
	if input.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: custodyTestAttempt, Number: 1, BindingID: launch.BindingID}) {
		return dispatch.TaskRelease{}, errors.New("the release did not attest the recorded launch binding")
	}
	c.opened = true
	return dispatch.TaskRelease{Task: task, ReleaseID: custodyTestRelease}, nil
}

type taskConfirmationTestClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	team             string
	acceptedRevision int64
	confirmations    int
}

func (c *taskConfirmationTestClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.acceptedRevision {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.confirmations++
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}
