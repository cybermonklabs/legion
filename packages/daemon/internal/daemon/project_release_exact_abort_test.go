package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type exactAbortReleaseRuntime struct {
	*fake.Runtime
	stop func(context.Context, runtime.Locator) error
	live func(runtime.ProjectSandbox, runtime.Locator) bool
}

func (r *exactAbortReleaseRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	return r.stop(ctx, loc)
}

func (r *exactAbortReleaseRuntime) ProjectTaskProcessAlive(_ context.Context, pod runtime.ProjectSandbox, loc runtime.Locator) (bool, error) {
	return r.live(pod, loc), nil
}

func exactAbortReleaseWorker(t *testing.T) (*projectReleaseCustodyFixture, *projectReleaser, *releaseRun, *releasePod, supervise.Claim, *exactAbortReleaseRuntime) {
	t.Helper()
	f := newProjectReleaseCustodyFixture(t, false, false)
	pod := runtime.ProjectSandbox{Name: "original-worker", UID: "owner-uid", PodUID: "worker-uid",
		Kind: runtime.ProjectSandboxIssue, Issue: custodyTestIssue, Tree: custodyTestIssue}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: f.launch.Claim,
		Incarnation: runtime.SandboxIncarnation(pod.PodUID, 1), Sandbox: &runtime.SandboxLocator{
			Namespace: "workers", Name: pod.Name, PodUID: pod.PodUID, Container: runtime.IssuePodContainer, Generation: 1}}
	f.rig.rt.ScriptSpawn(fake.SpawnResult{Locator: loc})
	f.pods.sandboxes = []runtime.ProjectSandbox{pod}
	transport := &exactAbortReleaseRuntime{Runtime: f.rig.rt}
	f.rig.sup.deps.Runtime = transport
	worker, _ := f.process(supervise.StateReady, true)
	saved, err := f.store.ReadTaskLaunch(t.Context(), f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || saved.EndedAt != nil || saved.ProcessGeneration != 1 || saved.Session != worker.Session ||
		!supervise.SameProjectReleaseLocator(saved.ProcessLocator, &loc) {
		t.Fatalf("the original process is not recorded as live: %+v, %v", saved, err)
	}
	row, claims, err := f.store.StartProjectRelease(t.Context(), "LEGION", time.Now, 0)
	if err != nil || len(claims) != 1 || claims[0].Token != worker.Token {
		t.Fatalf("select the original bound worker: %+v, %v", claims, err)
	}
	w := &workflowRuntime{bootStore: f.store, projectID: f.rig.project, dispatchProject: "LEGION",
		outbox: &outbox{supervisor: f.rig.sup}}
	r := &projectReleaser{ctx: t.Context(), project: f.rig.project, taskWorkflow: w, pods: f.pods,
		machines: f.rig.sup, now: time.Now, stopTimeout: 3 * time.Second, poll: 10 * time.Millisecond, log: quietLogger()}
	return f, r, &releaseRun{id: row.ID, bound: row.BoundAt}, &releasePod{sandbox: pod, stop: claims}, worker, transport
}

func TestExactProjectReleaseNoFrameKeepsTheOriginalGrantAcrossBoot(t *testing.T) {
	t.Parallel()
	f, r, run, pod, original, transport := exactAbortReleaseWorker(t)
	var stops, aborts atomic.Int32
	var restored atomic.Bool
	transport.live = func(worker runtime.ProjectSandbox, loc runtime.Locator) bool {
		return worker == pod.sandbox && supervise.SameProjectReleaseLocator(&loc, original.Locator)
	}
	transport.stop = func(ctx context.Context, loc runtime.Locator) error {
		worker, ok := runtime.ProjectReleaseWorker(ctx)
		if !ok || worker != pod.sandbox || !supervise.SameProjectReleaseLocator(&loc, original.Locator) || !f.closed.Load() {
			t.Error("STOP did not follow the exact original Close and worker")
		}
		if stops.Add(1) == 1 {
			return runtime.ErrProjectStopNotSent
		}
		return errors.New("boot reached STOP again")
	}
	const taskPath = "/api/v2/issues/" + custodyTestIssue + "/tasks/build/release/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case taskPath + "abort":
			// Decode the wire without depending on the new client or response types.
			var input struct {
				Operation int64  `json:"operation"`
				TeamRun   string `json:"team_run"`
				Attempt   string `json:"attempt"`
				ReleaseID string `json:"release_id"`
				Launches  []struct {
					Attempt   string `json:"attempt"`
					Number    uint64 `json:"number"`
					BindingID string `json:"binding_id"`
					Session   string `json:"session"`
				} `json:"launches"`
			}
			id := f.closeID.Load()
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || id == nil || input.ReleaseID != *id ||
				input.Operation != run.id || input.TeamRun != f.launch.TeamRun || input.Attempt != custodyTestAttempt ||
				len(input.Launches) != 1 || input.Launches[0].Attempt != custodyTestAttempt || input.Launches[0].Number != 1 ||
				input.Launches[0].BindingID != f.launch.BindingID || input.Launches[0].Session != original.Session {
				t.Errorf("Abort did not name the exact original Close and census: %+v, %v", input, err)
				http.Error(w, "wrong Abort", http.StatusConflict)
				return
			}
			restored.Store(true)
			if aborts.Add(1) == 1 {
				_, _ = w.Write([]byte("{"))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"task": "build", "release_id": *id, "restored_attempt": custodyTestAttempt})
		case taskPath + "close", taskPath + "open":
			t.Errorf("the release used a broad custody route: %s", req.URL.Path)
			http.Error(w, "wrong route", http.StatusConflict)
		case "/api/v2/issues/" + custodyTestIssue + "/workflow":
			response := httptest.NewRecorder()
			f.dispatchRequest(response, req)
			if response.Code != http.StatusOK {
				w.WriteHeader(response.Code)
				_, _ = w.Write(response.Body.Bytes())
				return
			}
			var snapshot dispatch.WorkflowSnapshot
			if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
				t.Error(err)
				return
			}
			snapshot.Labeled = true
			snapshot.Status = "in_progress"
			if restored.Load() {
				snapshot.Tasks[0].ClosedAt = nil
				snapshot.Tasks[0].ReleaseID = *f.closeID.Load()
			}
			_ = json.NewEncoder(w).Encode(snapshot)
		default:
			f.dispatchRequest(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	r.taskWorkflow.dispatch = client
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	_, err := r.stopPodClaims(ctx, run, pod, nil)
	if !errors.Is(err, runtime.ErrProjectStopNotSent) || stops.Load() != 1 || !f.closed.Load() {
		t.Fatalf("the first release did not reach one certified refusal after exact Close: %d STOPs, closed %t, %v", stops.Load(), f.closed.Load(), err)
	}
	if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	boot := &workflowRuntime{bootStore: f.store, dispatch: client, projectID: f.rig.project,
		dispatchProject: "LEGION", outbox: r.taskWorkflow.outbox}
	boot.releaseStopped, err = readReleaseStoppedClaims(ctx, f.store, f.rig.project, nil, quietLogger())
	if err != nil || boot.releaseStopped == nil || !slices.Contains(boot.releaseStopped.projectReleaseIDs, run.id) {
		t.Fatalf("boot did not read the release operation: %v", err)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	bootErr := boot.resumeProjectTaskReleases(ctx, client, snapshot)
	if stops.Load() != 1 {
		t.Fatalf("boot attempted STOP again despite the certified no-frame refusal: %d STOPs, %v", stops.Load(), bootErr)
	}
	if bootErr != nil || aborts.Load() != 2 || !restored.Load() || f.opened.Load() {
		t.Fatalf("the lost Abort reply did not settle through an exact retry: Abort requests %d, restored %t, ordinary Open %t, %v",
			aborts.Load(), restored.Load(), f.opened.Load(), bootErr)
	}
	if _, err := r.stopPodClaims(ctx, run, pod, nil); err == nil || stops.Load() != 1 {
		t.Fatalf("replaying the restored release reached STOP: %d STOPs, %v", stops.Load(), err)
	}
	launch, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || launch.EndedAt != nil || launch.BindingID != f.launch.BindingID || launch.Session != original.Session ||
		!supervise.SameProjectReleaseLocator(launch.ProcessLocator, original.Locator) {
		t.Fatalf("the original release binding or process changed: %+v, %v", launch, err)
	}
}

func TestExactProjectReleaseDeadlinePreservesTheGrantBeforeStopReturns(t *testing.T) {
	t.Parallel()
	f, r, run, pod, original, transport := exactAbortReleaseWorker(t)
	entered, allowReturn := make(chan struct{}), make(chan struct{})
	defer close(allowReturn)
	transport.live = func(worker runtime.ProjectSandbox, loc runtime.Locator) bool {
		return worker == pod.sandbox && supervise.SameProjectReleaseLocator(&loc, original.Locator)
	}
	transport.stop = func(ctx context.Context, _ runtime.Locator) error {
		frame := runtime.ProjectStopFrameFrom(ctx)
		if frame == nil {
			t.Error("the exact STOP carried no frame witness")
		}
		frame.Arm()
		close(entered)
		<-ctx.Done()
		<-allowReturn
		return errors.Join(runtime.ErrProjectStopNotSent, ctx.Err())
	}
	requested := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v2/issues/"+custodyTestIssue+"/tasks/build/release/abort" {
			f.dispatchRequest(w, req)
			return
		}
		if id := f.closeID.Load(); id != nil {
			operation, intent, err := f.store.ReadProjectTaskReleaseIntent(req.Context(), f.rig.project, *id)
			if err != nil || operation != run.id || intent.Abort != store.ProjectTaskAbortPending {
				t.Errorf("Abort reached Dispatch without the durable no-frame intent: operation %d, intent %+v, %v", operation, intent, err)
				http.Error(w, "Abort proof missing", http.StatusConflict)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"task": "build", "release_id": *id, "restored_attempt": custodyTestAttempt})
			requested <- struct{}{}
		}
	}))
	t.Cleanup(server.Close)
	r.taskWorkflow.dispatch = dispatch.New(server.URL, 1, server.Client().Transport)
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.stopPodClaims(ctx, run, pod, nil)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("deadline expired before the selected STOP reached its transport: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("release returned %v while STOP still held its reply, want its original deadline", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("the release waited for the STOP goroutine past its deadline")
	}
	select {
	case <-requested:
	case <-time.After(4 * time.Second):
		t.Fatal("the deadline returned but the exact pre-frame Abort never reached Dispatch")
	}
}

func TestExactProjectReleaseCannotAbortAnEarlierUncertainStop(t *testing.T) {
	t.Parallel()
	f, r, run, pod, original, transport := exactAbortReleaseWorker(t)
	r.taskWorkflow.dispatch = f.client
	var stops atomic.Int32
	transport.live = func(runtime.ProjectSandbox, runtime.Locator) bool { return true }
	transport.stop = func(ctx context.Context, loc runtime.Locator) error {
		target, scoped := runtime.ProjectReleaseWorker(ctx)
		if !scoped || target != pod.sandbox || !supervise.SameProjectReleaseLocator(&loc, original.Locator) {
			t.Error("recovery sent STOP outside the original worker")
		}
		if stops.Add(1) == 1 {
			return context.Canceled
		}
		return runtime.ErrProjectStopNotSent
	}
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	if _, err := r.stopPodClaims(ctx, run, pod, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first invocation did not return the uncertain cancellation: %v", err)
	}
	if _, err := r.stopPodClaims(ctx, run, pod, nil); !errors.Is(err, runtime.ErrProjectStopNotSent) || stops.Load() != 2 {
		t.Fatalf("the replay did not reach its own refusal: %d calls, %v", stops.Load(), err)
	}
	id := f.closeID.Load()
	operation, intent, err := f.store.ReadProjectTaskReleaseIntent(ctx, f.rig.project, *id)
	if err != nil || operation != run.id || intent.Abort != "" || f.opened.Load() {
		t.Fatalf("the replay used a later refusal to change earlier uncertainty: operation %d, intent %+v, ordinary Open %t, %v",
			operation, intent, f.opened.Load(), err)
	}
}
