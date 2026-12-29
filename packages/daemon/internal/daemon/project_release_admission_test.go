package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestProjectReleaseOrdersNativeTaskCloseAgainstALateTurn(t *testing.T) {
	t.Parallel()
	for _, turnWins := range []bool{true, false} {
		name := "the release wins before task close"
		if turnWins {
			name = "the turn wins before admission"
		}
		t.Run(name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixture(t, false, false)
			worker, loc := f.process(supervise.StateReady, true)
			ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 5*time.Second)
			t.Cleanup(cancel)
			machine, ok := f.rig.sup.Machine(worker.Token)
			if !ok {
				t.Fatal("the original native worker is missing")
			}

			closeEntered, allowClose := make(chan struct{}), make(chan struct{})
			var closeLatch sync.Once
			finishClose := func() { closeLatch.Do(func() { close(allowClose) }) }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues/"+custodyTestIssue+"/tasks/build/release/close-exact" {
					close(closeEntered)
					select {
					case <-allowClose:
					case <-r.Context().Done():
						return
					}
				}
				f.dispatchRequest(w, r)
			}))
			t.Cleanup(server.Close)
			t.Cleanup(finishClose)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			w := &workflowRuntime{bootStore: f.store, dispatch: client, projectID: f.rig.project, dispatchProject: "LEGION",
				outbox: &outbox{pool: f.store.Pool(), supervisor: f.rig.sup, records: record.NewStore(), dispatchProject: "LEGION"}}
			r := newProjectReleaser(&supervision{cfg: config.Config{Project: "LEGION", WorkerStopTimeout: time.Second},
				log: quietLogger(), plan: plan{project: f.rig.project, release: &projectRelease{}}, supervisor: f.rig.sup}, f.store, w)
			row, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			run := &releaseRun{id: row.ID, bound: row.BoundAt}
			pod := &releasePod{sandbox: runtime.ProjectSandbox{Issue: custodyTestIssue, Tree: custodyTestIssue},
				stop: []store.ProjectReleaseClaim{{Token: worker.Token, Issue: worker.Issue, Tree: worker.Tree,
					Session: worker.Session, Generation: worker.Generation, Locator: &loc}}}
			basis := r.issueViews(custodyTestIssue)
			if len(basis) != 1 || basis[0].Token != worker.Token || basis[0].State != supervise.StateReady {
				t.Fatalf("initial quiet basis = %+v", basis)
			}
			eligible := func(want bool) {
				t.Helper()
				got, err := client.TaskLaunchEligible(ctx, f.launch.TaskLaunch, worker.Session, f.launch.TaskLaunchProof)
				if err != nil || got != want {
					t.Fatalf("the exact native grant is eligible = %t, error %v, want %t", got, err, want)
				}
			}
			eligible(true)
			turn := supervise.StreamTurnStart{Claim: worker.Token}
			if turnWins {
				finishClose()
				if err := machine.Handle(ctx, turn); err != nil || machine.View().State != supervise.StateWorking {
					t.Fatalf("the late turn did not start: state %s, error %v", machine.View().State, err)
				}
				pending, err := r.stopPodClaims(ctx, run, pod, basis)
				eligible(true)
				if f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
					t.Fatal("release changed native custody while its late turn was working")
				}
				if !errors.Is(err, errProjectReleaseActivityChanged) || len(pending) != 0 {
					t.Fatalf("a late turn must send release back to the passive wait: pending %v, error %v", pending, err)
				}
				return
			}

			stopEntered, allowStop := make(chan runtime.Locator, 1), make(chan struct{})
			var stopLatch sync.Once
			finishStop := func() { stopLatch.Do(func() { close(allowStop) }) }
			t.Cleanup(finishStop)
			f.rig.rt.HoldStop(func(stopped runtime.Locator) {
				stopEntered <- stopped
				<-allowStop
			})
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			done := make(chan error, 1)
			go func() {
				pending, err := r.stopPodClaims(ctx, run, pod, basis)
				if err == nil && len(pending) != 0 {
					err = errors.New("the native claim did not settle after STOP")
				}
				done <- err
			}()
			select {
			case <-closeEntered:
			case err := <-done:
				t.Fatalf("release returned before the exact grant close: %v", err)
			case <-ctx.Done():
				t.Fatal("release did not reach the exact grant close")
			}
			eligible(true)
			waiting, stopWaiting := context.WithTimeout(ctx, 100*time.Millisecond)
			err = machine.Handle(waiting, turn)
			stopWaiting()
			if !errors.Is(err, context.DeadlineExceeded) || machine.View().State != supervise.StateReady {
				t.Fatalf("a late turn entered during admitted close: state %s, error %v", machine.View().State, err)
			}
			finishClose()
			select {
			case stopped := <-stopEntered:
				if stopped.Incarnation != loc.Incarnation {
					t.Fatalf("the grant close stopped a different process: %+v", stopped)
				}
			case err := <-done:
				t.Fatalf("release returned before its admitted end: %v", err)
			case <-ctx.Done():
				t.Fatal("the admitted end did not reach STOP")
			}
			eligible(false)
			finishStop()
			select {
			case err := <-done:
				if err != nil || !f.opened.Load() {
					t.Fatalf("normal release did not reopen the ended native grant: reopened %t, error %v", f.opened.Load(), err)
				}
			case <-ctx.Done():
				t.Fatal("release did not settle the exact native claim")
			}
		})
	}
}

func forcedReleaseCustody(t *testing.T) (*projectReleaseCustodyFixture, *projectReleaser, *releaseRun, *releasePod, supervise.Claim) {
	t.Helper()
	f, r, run, pod, worker := projectReleaseCustodyWorker(t)
	row, _, err := f.store.StartProjectRelease(t.Context(), "LEGION", time.Now, 0)
	if err != nil {
		t.Fatal(err)
	}
	run.id, run.bound = row.ID, row.BoundAt
	return f, r, run, pod, worker
}

func projectReleaseCustodyWorker(t *testing.T) (*projectReleaseCustodyFixture, *projectReleaser, *releaseRun, *releasePod, supervise.Claim) {
	t.Helper()
	f := newProjectReleaseCustodyFixture(t, false, false)
	worker, loc := f.process(supervise.StateReady, true)
	w := &workflowRuntime{bootStore: f.store, dispatch: f.client, projectID: f.rig.project, dispatchProject: "LEGION",
		outbox: &outbox{pool: f.store.Pool(), supervisor: f.rig.sup, records: record.NewStore(), dispatchProject: "LEGION"}}
	r := newProjectReleaser(&supervision{cfg: config.Config{Project: "LEGION", WorkerStopTimeout: time.Second},
		log: quietLogger(), plan: plan{project: f.rig.project, release: &projectRelease{}}, supervisor: f.rig.sup}, f.store, w)
	run := &releaseRun{}
	pod := &releasePod{sandbox: runtime.ProjectSandbox{Issue: worker.Issue, Tree: worker.Tree},
		stop: []store.ProjectReleaseClaim{{Token: worker.Token, Issue: worker.Issue, Tree: worker.Tree,
			Session: worker.Session, Generation: worker.Generation, Locator: &loc}}}
	return f, r, run, pod, worker
}

func TestProjectReleaseBoundRetriesTheSameBusyWorker(t *testing.T) {
	t.Parallel()
	f, r, run, pod, worker := forcedReleaseCustody(t)
	r.stopTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 8*time.Second)
	defer cancel()
	machine, found := f.rig.sup.Machine(worker.Token)
	if !found {
		t.Fatal("the inventoried worker has no machine")
	}
	held, unlock := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(unlock) })
	defer release()
	machine.OnDurableState(func(_ supervise.Claim, state supervise.ClaimState) {
		if state == supervise.StateWorking {
			close(held)
			<-unlock
		}
	})
	turn := make(chan error, 1)
	go func() {
		turn <- machine.Handle(pg.ForConcurrentWorker(ctx), supervise.StreamTurnStart{Claim: worker.Token})
	}()
	select {
	case <-held:
	case err := <-turn:
		t.Fatalf("the turn returned before it held the machine: %v", err)
	case <-ctx.Done():
		t.Fatal("the worker's durable turn never held the machine")
	}
	if _, _, releaseEarly, err := r.admitPodRelease(ctx, run, pod, nil, true); !errors.Is(err, errProjectReleaseAdmissionBusy) {
		if releaseEarly != nil {
			releaseEarly()
		}
		t.Fatalf("the locked exact worker must be retryable: %v", err)
	}
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	done := make(chan error, 1)
	go func() {
		_, err := r.stopPodClaims(ctx, run, pod, nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("release returned while its original machine was locked: %v", err)
	case <-time.After(2 * r.poll):
	}
	if f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
		t.Fatal("release touched custody or STOP while the exact machine was locked")
	}
	release()
	select {
	case err := <-turn:
		if err != nil {
			t.Fatalf("the held turn did not finish: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the held turn did not return")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("release did not retry the same inventoried worker: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("release did not settle after the machine unlocked")
	}
	calls := f.rig.rt.CallsOf("Stop")
	if len(calls) != 1 || !supervise.SameProjectReleaseLocator(&calls[0].Locator, worker.Locator) || !f.opened.Load() {
		t.Fatalf("release did not end and reopen the exact worker: STOPs %+v, reopened %t", calls, f.opened.Load())
	}
}

func TestProjectReleaseBoundRefusesAChangedInventoriedWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*store.ProjectReleaseClaim)
	}{
		{"generation", func(c *store.ProjectReleaseClaim) { c.Generation++ }},
		{"session", func(c *store.ProjectReleaseClaim) { c.Session = "the-inventoried-session" }},
		{"process", func(c *store.ProjectReleaseClaim) { c.Locator.Incarnation = "the-inventoried-process" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r, run, pod, worker := forcedReleaseCustody(t)
			tc.change(&pod.stop[0])
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			_, err := r.stopPodClaims(ctx, run, pod, nil)
			if !errors.Is(err, supervise.ErrProjectReleaseTargetChanged) {
				t.Fatalf("forced release of a changed %s = %v", tc.name, err)
			}
			machine, found := f.rig.sup.Machine(worker.Token)
			if !found {
				t.Fatal("the successor has no machine")
			}
			original := pod.stop[0]
			target := supervise.ProjectReleaseTarget{Claim: original.Token, Issue: original.Issue, Tree: original.Tree,
				Generation: original.Generation, Session: original.Session, Locator: original.Locator}
			err = machine.Handle(ctx, supervise.RequestEnd{Claim: worker.Token, ProjectRelease: true,
				CutsTurn: true, ProjectTarget: &target})
			if !errors.Is(err, supervise.ErrProjectReleaseTargetChanged) {
				t.Fatalf("a STOP carrying stale %s reached the current machine: %v", tc.name, err)
			}
			eligible, err := f.client.TaskLaunchEligible(ctx, f.launch.TaskLaunch, worker.Session, f.launch.TaskLaunchProof)
			if err != nil || !eligible || f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("forced release touched the successor's grant or process: eligible %t, error %v, closed %t", eligible, err, f.closed.Load())
			}
		})
	}
	t.Run("same name successor Pod", func(t *testing.T) {
		f, r, run, pod, worker := forcedReleaseCustody(t)
		pod.sandbox.Name, pod.sandbox.PodUID, pod.sandbox.UID = "issue-pod", "inventoried-pod", "sandbox-owner"
		pod.sandbox.Kind = runtime.ProjectSandboxIssue
		successor := pod.sandbox
		successor.PodUID = "successor-pod"
		f.pods.sandboxes = []runtime.ProjectSandbox{successor}
		r.pods = f.pods
		ctx := pg.Worker(t.Context(), pg.ClassSupervise)
		if _, err := r.stopPodClaims(ctx, run, pod, nil); !errors.Is(err, supervise.ErrProjectReleaseTargetChanged) {
			t.Fatalf("release of an inventoried worker after Pod replacement = %v", err)
		}
		eligible, err := f.client.TaskLaunchEligible(ctx, f.launch.TaskLaunch, worker.Session, f.launch.TaskLaunchProof)
		if err != nil || !eligible || f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
			t.Fatalf("release touched custody or STOP after replacing the Pod: eligible %t, error %v, closed %t", eligible, err, f.closed.Load())
		}
	})
}

func TestProjectReleaseBoundIncludesDurableNativeLocatorRecovery(t *testing.T) {
	t.Parallel()
	f, r, run, pod, worker := forcedReleaseCustody(t)
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 8*time.Second)
	t.Cleanup(cancel)
	if _, err := f.store.Pool().Exec(ctx, `update task_agent_launches set process_locator = null where binding_id = $1`, f.launch.BindingID); err != nil {
		t.Fatal(err)
	}
	locking := pg.Worker(ctx, pg.ClassSupervise)
	tx, err := f.store.Pool().BeginTx(locking, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(locking)) })
	if _, err := tx.Exec(locking, `update claims set activity_background = true where token = $1`, worker.Token); err != nil {
		t.Fatal(err)
	}
	_, err = r.stopPodClaims(ctx, run, pod, nil)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("blocked locator proof must leave the worker and grant before the caller deadline: error %v, caller %v, closed %t",
			err, ctx.Err(), f.closed.Load())
	}
	if err := tx.Rollback(locking); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	retry, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, 0)
	if err != nil {
		t.Fatal(err)
	}
	run.id, run.bound = retry.ID, retry.BoundAt
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if _, err := r.stopPodClaims(ctx, run, pod, nil); err != nil {
		t.Fatalf("the unchanged exact worker could not pass custody recovery after the row unlocked: %v", err)
	}
	launch, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || !f.opened.Load() || launch.EndedAt == nil || !supervise.SameProjectReleaseLocator(launch.ProcessLocator, worker.Locator) {
		t.Fatalf("ordinary reopen did not retain the exact end: launch %+v, error %v, reopened %t", launch, err, f.opened.Load())
	}
}

func TestProjectReleaseBoundRecoversAnExactCloseWithALostReply(t *testing.T) {
	t.Parallel()
	f, r, run, pod, worker := forcedReleaseCustody(t)
	exactClose := "/api/v2/issues/" + custodyTestIssue + "/tasks/build/release/close-exact"
	var lost sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != exactClose {
			f.dispatchRequest(w, req)
			return
		}
		first := false
		lost.Do(func() { first = true })
		if !first {
			f.dispatchRequest(w, req)
			return
		}
		recorded := httptest.NewRecorder()
		f.dispatchRequest(recorded, req)
		if recorded.Code != http.StatusOK || f.closeID.Load() == nil {
			t.Error("the planted reply loss did not commit the native close")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{"))
	}))
	t.Cleanup(server.Close)
	r.taskWorkflow.dispatch = dispatch.New(server.URL, 1, server.Client().Transport)
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	if _, err := r.stopPodClaims(ctx, run, pod, nil); err != nil {
		t.Fatalf("release did not recover the same committed close: %v", err)
	}
	calls := f.rig.rt.CallsOf("Stop")
	if !f.closed.Load() || !f.opened.Load() || len(calls) != 1 || calls[0].Locator.Incarnation != worker.Locator.Incarnation {
		t.Fatalf("the recovered close did not end and reopen the exact worker: closed %t, reopened %t, STOP calls %+v",
			f.closed.Load(), f.opened.Load(), calls)
	}
}

func TestProjectReleaseIssueKeyWaitConsumesTheStopBudget(t *testing.T) {
	t.Parallel()
	for _, withinBudget := range []bool{false, true} {
		name := "refusal while the key stays held"
		if withinBudget {
			name = "exact STOP after the key unlocks"
		}
		t.Run(name, func(t *testing.T) {
			checkProjectReleaseWait(t, withinBudget, func(ctx context.Context, f *projectReleaseCustodyFixture, r *projectReleaser) (<-chan struct{}, func()) {
				e, err := engine.New(engine.Config{Pool: f.store.PG(), Project: "LEGION", Log: quietLogger()})
				if err != nil {
					t.Fatal(err)
				}
				r.taskWorkflow.taskIssues = &taskIssueQueue{engine: e}
				holding, unlock := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(unlock) })
				t.Cleanup(release)
				go func() {
					_, _ = e.Submit(pg.ForConcurrentWorker(ctx), engine.Task{
						Name: "hold the release issue", Keys: []engine.Key{engine.Issue(custodyTestIssue)}, Root: engine.NoTree(),
						Open: func(ctx context.Context) error {
							close(holding)
							select {
							case <-unlock:
								return nil
							case <-ctx.Done():
								return ctx.Err()
							}
						},
					})
				}()
				select {
				case <-holding:
				case <-ctx.Done():
					t.Fatal("the stored task issue key was never held")
				}
				observed := make(chan struct{})
				go func() {
					tick := time.NewTicker(5 * time.Millisecond)
					defer tick.Stop()
					for e.Series().QueuedTasks != 1 {
						select {
						case <-tick.C:
						case <-ctx.Done():
							return
						}
					}
					close(observed)
				}()
				return observed, release
			})
		})
	}
}

func TestProjectReleaseCloseWaitConsumesTheStopBudget(t *testing.T) {
	t.Parallel()
	for _, withinBudget := range []bool{false, true} {
		name := "refusal while Close stays held"
		if withinBudget {
			name = "exact STOP after Close replies"
		}
		t.Run(name, func(t *testing.T) {
			checkProjectReleaseWait(t, withinBudget, func(_ context.Context, f *projectReleaseCustodyFixture, r *projectReleaser) (<-chan struct{}, func()) {
				entered, reply := make(chan struct{}), make(chan struct{})
				observe := sync.OnceFunc(func() { close(entered) })
				release := sync.OnceFunc(func() { close(reply) })
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+custodyTestIssue+"/tasks/build/release/close-exact" {
						observe()
						select {
						case <-reply:
						case <-req.Context().Done():
							return
						}
						if !withinBudget || req.Context().Err() != nil {
							return
						}
					}
					f.dispatchRequest(w, req)
				}))
				t.Cleanup(server.Close)
				t.Cleanup(release)
				r.taskWorkflow.dispatch = dispatch.New(server.URL, 1, server.Client().Transport)
				return entered, release
			})
		})
	}
}

func checkProjectReleaseWait(t *testing.T, withinBudget bool, hold func(context.Context, *projectReleaseCustodyFixture, *projectReleaser) (<-chan struct{}, func())) {
	t.Helper()
	f, r, run, pod, worker := projectReleaseCustodyWorker(t)
	r.pods = f.pods
	r.stopTimeout = 2 * time.Second
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 8*time.Second)
	defer cancel()
	waiting, release := hold(ctx, f, r)
	basis := r.issueViews(custodyTestIssue)
	row, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	run.id, run.bound = row.ID, row.BoundAt
	run.result.Sandboxes = []api.ReleasedSandbox{{Name: "issue-pod", Issue: custodyTestIssue}}
	sent := make(chan time.Time, 1)
	f.rig.rt.HoldStop(func(runtime.Locator) { sent <- time.Now() })
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	done := make(chan time.Time, 1)
	go func() {
		operation := pg.ForConcurrentWorker(ctx)
		pending, err := r.stopPodClaims(operation, run, pod, basis)
		r.stopAndDelete(operation, run, pod, pending, err)
		done <- time.Now()
	}()
	cutoff := time.NewTimer(time.Until(run.bound))
	defer cutoff.Stop()
	select {
	case <-waiting:
	case at := <-done:
		t.Fatalf("release finished at %v before the selected wait", at)
	case <-cutoff.C:
		t.Fatal("the selected wait did not begin before the original cutoff")
	}
	select {
	case at := <-sent:
		t.Fatalf("a STOP reached the worker at %v while Close or the issue key was held", at)
	case at := <-done:
		t.Fatalf("release finished at %v before the cutoff elapsed", at)
	case <-cutoff.C:
	}
	if f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
		t.Fatal("the held wait let Close or STOP through before the cutoff")
	}
	if withinBudget {
		release()
	}
	watchdog := time.NewTimer(time.Until(run.bound.Add(r.stopTimeout + time.Second)))
	defer watchdog.Stop()
	select {
	case at := <-done:
		t.Logf("release result persisted by %v, original cutoff %v", at, run.bound)
	case <-watchdog.C:
		t.Fatal("release did not persist its result within the original cutoff and STOP budget")
	}
	state, found, err := f.store.ReadProjectRelease(ctx, f.rig.project)
	if err != nil || !found {
		t.Fatalf("read the durable release result: found %t, error %v", found, err)
	}
	view, err := api.ProjectReleaseResponseOf(state)
	if err != nil || len(view.Result.Sandboxes) != 1 {
		t.Fatalf("read the durable disposition of the sandbox: %+v, %v", view, err)
	}
	line := view.Result.Sandboxes[0]
	calls := f.rig.rt.CallsOf("Stop")
	if !withinBudget {
		if len(calls) != 0 || f.closed.Load() || line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, context.DeadlineExceeded.Error()) {
			t.Fatalf("held wait did not persist a refusal without Close or STOP: %+v, closed %t, STOPs %+v", line, f.closed.Load(), calls)
		}
		release()
		return
	}
	var at time.Time
	select {
	case at = <-sent:
	default:
		t.Fatal("the released wait never reached the worker STOP boundary")
	}
	if len(calls) != 1 || !supervise.SameProjectReleaseLocator(&calls[0].Locator, worker.Locator) ||
		at.Before(run.bound) || at.After(run.bound.Add(r.stopTimeout)) || !f.opened.Load() {
		t.Fatalf("STOP at %v, cutoff %v, calls %+v, reopened %t: want one exact STOP within the budget",
			at, run.bound, calls, f.opened.Load())
	}
}

const projectReleaseActivitySecret = "fixture-project-release-activity"

func registerProjectReleaseActivity(t *testing.T, ctx context.Context, f *projectReleaseCustodyFixture, worker supervise.Claim) {
	t.Helper()
	machine, found := f.rig.sup.Machine(worker.Token)
	if !found {
		t.Fatal("the activity worker is missing")
	}
	hash := sha256.Sum256([]byte(projectReleaseActivitySecret))
	if err := machine.Handle(ctx, supervise.RequestRegister{
		Claim: worker.Token, Generation: worker.Generation, Session: worker.Session, SessionFile: worker.SessionFile,
		CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion() - 1,
	}); err != nil {
		t.Fatalf("register the activity worker's original session: %v", err)
	}
	if current := machine.View().Claim; current.State != supervise.StateReady || current.Session != worker.Session ||
		current.Generation != worker.Generation || !supervise.SameProjectReleaseLocator(current.Locator, worker.Locator) {
		t.Fatalf("registration changed the original ready worker: %+v", current)
	}
}

func postProjectReleaseActivity(ctx context.Context, handler http.Handler, c supervise.Claim, at time.Time, running bool) *httptest.ResponseRecorder {
	report := claim.ActivityRequest{ClaimToken: c.Token, SessionID: c.Session, Secret: projectReleaseActivitySecret,
		Activity: claim.SessionActivity{At: at, BackgroundWork: claim.BackgroundWork{Running: running}}}
	if running {
		report.Activity.BackgroundWork.Kinds = []string{"subagent"}
	}
	raw, err := json.Marshal(report)
	if err != nil {
		panic(err)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(raw)))
	return w
}

func TestProjectReleaseOrdersAuthenticatedActivityThroughExactStop(t *testing.T) {
	t.Parallel()
	f, r, run, pod, worker := projectReleaseCustodyWorker(t)
	r.stopTimeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 10*time.Second)
	defer cancel()
	registerProjectReleaseActivity(t, ctx, f, worker)
	other := worker
	other.Issue, other.Tree = "LEGION-902", "LEGION-902"
	other.Token = mustClaimToken(t, other.Issue, other.Role)
	other.Session = "session-unrelated-activity"
	other.BootTokenHash = nil
	life, err := f.store.OpenTreeLifecycle(ctx, other.Project, other.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	other.TreeEpoch = life.Epoch
	loc, err := f.rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: other.Token, Project: other.Project,
		Issue: other.Issue, Tree: other.Tree, Role: other.Role, Generation: other.Generation})
	if err != nil {
		t.Fatal(err)
	}
	other.Locator = &loc
	if _, err := f.store.PutClaim(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := createPinnedForTest(t, f.rig.sup, ctx, other); err != nil {
		t.Fatal(err)
	}
	registerProjectReleaseActivity(t, ctx, f, other)

	at := time.Now().UTC().Truncate(time.Microsecond)
	quietAt := at.Add(-time.Second)
	quietHandler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: f.rig.sup, Project: f.rig.project,
		ClaimActivity: f.store, Log: quietLogger()}).Handler
	if response := postProjectReleaseActivity(ctx, quietHandler, worker, quietAt, false); response.Code != http.StatusNoContent {
		t.Fatalf("initial authenticated quiet activity returned %d: %s", response.Code, response.Body)
	}
	row, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	run.id, run.bound = row.ID, row.BoundAt
	basis, quiet := r.waitForPodActivity(ctx, run.bound, worker.Issue)
	if !quiet || len(basis) != 1 || basis[0].Token != worker.Token {
		t.Fatalf("release did not find the authenticated worker's quiet SQL basis: %v, %+v", quiet, basis)
	}

	authenticated, continueActivity := make(chan struct{}), make(chan struct{})
	allowActivity := sync.OnceFunc(func() { close(continueActivity) })
	defer allowActivity()
	var latch sync.Once
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: f.rig.sup, Project: f.rig.project,
		ClaimActivity: f.store, Log: quietLogger(), PluginRelaunchable: true, NoPluginInstall: func(c supervise.Claim) bool {
			if c.Token == worker.Token {
				latch.Do(func() {
					close(authenticated)
					<-continueActivity
				})
			}
			return true
		}}).Handler
	activityCtx, cancelActivity := context.WithCancel(pg.ForConcurrentWorker(ctx))
	defer cancelActivity()
	report := make(chan *httptest.ResponseRecorder, 1)
	go func() { report <- postProjectReleaseActivity(activityCtx, handler, worker, at, true) }()
	select {
	case <-authenticated:
	case response := <-report:
		t.Fatalf("activity returned %d before the authenticated request reached its latch: %s", response.Code, response.Body)
	case <-ctx.Done():
		t.Fatal("activity never passed authentication")
	}

	stopEntered, continueStop := make(chan runtime.Locator, 1), make(chan struct{})
	allowStop := sync.OnceFunc(func() { close(continueStop) })
	defer allowStop()
	f.rig.rt.HoldStop(func(loc runtime.Locator) {
		stopEntered <- loc
		select {
		case <-continueStop:
		case <-ctx.Done():
		}
	})
	f.rig.rt.FailStop(runtime.ErrProjectStopNotSent)
	released := make(chan error, 1)
	go func() {
		_, err := r.stopPodClaims(pg.ForConcurrentWorker(ctx), run, pod, basis)
		released <- err
	}()
	select {
	case loc := <-stopEntered:
		if !supervise.SameProjectReleaseLocator(&loc, worker.Locator) || !f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
			t.Fatalf("incorrect pre-frame boundary: locator %+v, Close %t, STOP calls %+v",
				loc, f.closed.Load(), f.rig.rt.CallsOf("Stop"))
		}
	case err := <-released:
		t.Fatalf("release did not enter the exact End before activity resumed: %v", err)
	case <-ctx.Done():
		t.Fatal("release did not reach the held STOP writer")
	}

	allowActivity()
	select {
	case response := <-report:
		stored, found, err := f.store.ClaimActivity(ctx, worker.Token, worker.Generation)
		t.Fatalf("authenticated activity returned HTTP %d before the exact STOP could send a frame: stored=%+v found=%t err=%v body=%s",
			response.Code, stored, found, err, response.Body)
	case <-time.After(200 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal("the fixture deadline expired while observing the activity request")
	}
	if stored, found, err := f.store.ClaimActivity(ctx, worker.Token, worker.Generation); err != nil || !found ||
		!stored.At.Equal(quietAt) || stored.Background || len(stored.Kinds) != 0 {
		t.Fatalf("the in-flight exact STOP allowed a new background hold: %+v, found %t, error %v", stored, found, err)
	}
	if response := postProjectReleaseActivity(pg.ForConcurrentWorker(ctx), handler, other, at, true); response.Code != http.StatusNoContent {
		t.Fatalf("a separate claim's authenticated activity returned %d while the exact STOP waited: %s", response.Code, response.Body)
	}
	if stored, found, err := f.store.ClaimActivity(ctx, other.Token, other.Generation); err != nil || !found || !stored.At.Equal(at) || !stored.Background {
		t.Fatalf("a separate claim's background hold did not reach SQL: %+v, found %t, error %v", stored, found, err)
	}

	allowStop()
	select {
	case err := <-released:
		if !errors.Is(err, runtime.ErrProjectStopNotSent) || f.opened.Load() {
			t.Fatalf("the scripted no-frame STOP gave error %v and Open %t", err, f.opened.Load())
		}
	case <-ctx.Done():
		t.Fatal("release waited on the activity request after STOP returned")
	}
	select {
	case response := <-report:
		if response.Code != http.StatusNoContent {
			t.Fatalf("the original session's activity after an unsent STOP returned %d: %s", response.Code, response.Body)
		}
	case <-ctx.Done():
		t.Fatal("no-frame cleanup did not release the original session's activity request")
	}
	stored, found, err := f.store.ClaimActivity(ctx, worker.Token, worker.Generation)
	if err != nil || !found || !stored.At.Equal(at) || !stored.Background || strings.Join(stored.Kinds, ",") != "subagent" {
		t.Fatalf("the original session's real SQL write after no-frame cleanup = %+v, found %t, error %v", stored, found, err)
	}
	current, found, err := f.store.ReadClaim(ctx, worker.Token)
	if err != nil || !found || current.Session != worker.Session || current.Generation != worker.Generation ||
		!supervise.SameProjectReleaseLocator(current.Locator, worker.Locator) {
		t.Fatalf("no-frame STOP changed the original session: %+v, found %t, error %v", current, found, err)
	}
}

func TestProjectReleaseKeepsAuthenticatedActivityThatWinsBeforeAdmission(t *testing.T) {
	t.Parallel()
	f, r, run, pod, worker := projectReleaseCustodyWorker(t)
	ctx, cancel := context.WithTimeout(pg.Worker(t.Context(), pg.ClassSupervise), 10*time.Second)
	defer cancel()
	registerProjectReleaseActivity(t, ctx, f, worker)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: f.rig.sup, Project: f.rig.project,
		ClaimActivity: f.store, Log: quietLogger()}).Handler
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Second)
	if response := postProjectReleaseActivity(ctx, handler, worker, at, false); response.Code != http.StatusNoContent {
		t.Fatalf("initial authenticated activity returned %d: %s", response.Code, response.Body)
	}
	basis := r.issueViews(worker.Issue)
	if len(basis) != 1 || r.background(ctx, basis).holds() {
		t.Fatal("the selected claim was not quiet after its initial authenticated report")
	}
	row, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	run.id, run.bound = row.ID, row.BoundAt
	at = at.Add(time.Second)
	if response := postProjectReleaseActivity(ctx, handler, worker, at, true); response.Code != http.StatusNoContent {
		t.Fatalf("authenticated background activity returned %d: %s", response.Code, response.Body)
	}
	stored, found, err := f.store.ClaimActivity(ctx, worker.Token, worker.Generation)
	if err != nil || !found || !stored.At.Equal(at) || !stored.Background || !r.background(ctx, r.issueViews(worker.Issue)).holds() {
		t.Fatalf("authenticated background activity did not hold release: %+v, found %t, error %v", stored, found, err)
	}
	if _, err := r.stopPodClaims(ctx, run, pod, basis); !errors.Is(err, errProjectReleaseActivityChanged) {
		t.Fatalf("a stale quiet basis returned %v after background activity won", err)
	}
	if f.closed.Load() || len(f.rig.rt.CallsOf("Stop")) != 0 {
		t.Fatal("early release closed or stopped a claim whose authenticated activity held the pod")
	}
}
