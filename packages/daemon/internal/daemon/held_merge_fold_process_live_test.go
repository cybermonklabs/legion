//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldMergeFoldProcessRuntime struct {
	*composedWorkerRuntime
	built      *built
	beforeStop func(context.Context, runtime.Locator)
}

func (r *heldMergeFoldProcessRuntime) tune(o *overrides) {
	o.runtime = fakeRuntime(r, r.built).runtime
}

func (r *heldMergeFoldProcessRuntime) subprocess(loc runtime.Locator) *composedChild {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.processes[composedProcessOf(loc)]; p != nil {
		return p.child
	}
	return nil
}

func (r *heldMergeFoldProcessRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if r.beforeStop != nil {
		r.beforeStop(ctx, loc)
	}
	return r.composedWorkerRuntime.Stop(ctx, loc)
}

func (r *heldMergeFoldProcessRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	if r.beforeStop != nil {
		r.beforeStop(ctx, loc)
	}
	return r.composedWorkerRuntime.StopTaskScope(ctx, loc, generation)
}

func (r *heldMergeFoldProcessRuntime) Release(ctx context.Context, known runtime.Known) error {
	if err := known.Validate(); err != nil {
		return err
	}
	if known.Locator != nil {
		if child := r.subprocess(*known.Locator); child != nil {
			if r.beforeStop != nil {
				r.beforeStop(ctx, *known.Locator)
			}
			if err := child.stop(ctx); err != nil {
				return err
			}
		}
	}
	return r.Runtime.Release(ctx, known)
}

func (r *heldMergeFoldProcessRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	child := r.subprocess(loc)
	seen, err := r.composedWorkerRuntime.Probe(ctx, loc)
	if err != nil || child == nil {
		return seen, err
	}
	select {
	case <-child.done:
		if child.command.ProcessState == nil {
			return seen, fmt.Errorf("wait on fold worker %d: %v", child.command.Process.Pid, child.waitErr)
		}
		seen.Kind = runtime.Gone
	default:
		_, running, err := startTicks(child.command.Process.Pid)
		if err != nil {
			return seen, err
		}
		seen.Kind = runtime.Uncertain
		if running {
			seen.Kind = runtime.Alive
		}
	}
	return seen, nil
}

type heldMergeFoldWorker struct {
	child     *heldMergeChild
	runtime   *heldMergeFoldProcessRuntime
	launch    store.SavedTaskLaunch
	confirmed dispatch.WorkflowLaunch
	process   *composedChild
	ticks     uint64
	ended     time.Time
}

func startFoldSubprocess(t *testing.T, rt *heldMergeFoldProcessRuntime, spec runtime.SpawnSpec) (*composedChild, uint64) {
	t.Helper()
	process, err := rt.startWorker(t.Context(), spec, exec.Command("/bin/sleep", "86400"))
	if err != nil {
		t.Fatalf("start the fold worker subprocess for %s: %v", spec.Claim, err)
	}
	pid := process.command.Process.Pid
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), heldMergeCloseWait)
		defer cancel()
		if err := process.stop(ctx); err != nil {
			t.Errorf("reap worker %s at pid %d: %v", spec.Claim, pid, err)
		}
	})
	ticks, running, err := startTicks(pid)
	if err != nil || !running || ticks == 0 {
		t.Fatalf("read the running fold worker %s at pid %d: start ticks %d, running %t, error %v", spec.Claim, pid, ticks, running, err)
	}
	return process, ticks
}

func (w *heldMergeFoldWorker) running() error {
	pid := w.process.command.Process.Pid
	select {
	case <-w.process.done:
		return fmt.Errorf("pid %d exited: %v", pid, w.process.waitErr)
	default:
	}
	ticks, running, err := startTicks(pid)
	if err != nil || !running || ticks != w.ticks || w.process.killed.Load() {
		return fmt.Errorf("pid %d start ticks %d, want %d, running %t, signaled %t, error %v",
			pid, ticks, w.ticks, running, w.process.killed.Load(), err)
	}
	return nil
}

func readFoldExecutionEnd(t *testing.T, st *store.Store, launch store.SavedTaskLaunch) *time.Time {
	t.Helper()
	var executionEnded *time.Time
	if err := st.Pool().QueryRow(t.Context(), `select execution_ended_at from task_agent_launches
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid and team_run = $6::uuid`,
		launch.Issue, launch.Task, launch.Attempt, launch.Launch, launch.BindingID, launch.TeamRun).Scan(&executionEnded); err != nil {
		t.Fatalf("read the execution end for %s attempt %s launch %d: %v", launch.Issue, launch.Attempt, launch.Launch, err)
	}
	return executionEnded
}

func TestStaleTaskReleaseLeavesTheReplacementProcessAlive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	rt := &heldMergeFoldProcessRuntime{composedWorkerRuntime: newComposedWorkerRuntime(r.rt)}
	const agent, firstModel, secondModel = "same-worker", "test-provider/first", "test-provider/second"
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = st, st, rt
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{firstModel, secondModel}}}

	var slots []dispatch.WorkflowTaskSlot
	repository := "acme/fold-release"
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Repository: &repository}
	token, err := claim.AgentToken(r.project, snapshot.Issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	r.rt.ScriptPodRepository(token, repository)
	for _, task := range []struct{ key, model string }{{"old-work", firstModel}, {"new-work", secondModel}} {
		take, err := st.ReserveTaskTake(ctx, snapshot.Issue, task.key, 1)
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewString()
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		slots = append(slots, dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, Role: "implementer", Attempt: attempt,
			TeamRun: take.TeamRun, ReadinessRevision: 2, LaunchReady: true})
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: attempt, Task: task.key, TaskKey: task.key, TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: task.key, BlockID: task.key, Role: "implementer", Type: "implementation", Agent: agent, Model: task.model}})
	}
	client := &foldStaleReleaseClient{first: slots[0], second: slots[1], st: st, agent: agent,
		placement: report.Placement{Workspace: "issue", PlaceKey: snapshot.Issue, Repository: repository}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: snapshot.Project, projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	read := func(slot dispatch.WorkflowTaskSlot) store.SavedTaskLaunch {
		t.Helper()
		id := claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: slot.Attempt, Launch: 1}
		got, err := st.ReadTaskLaunch(ctx, id, slot.TeamRun)
		if err != nil || got.BindingID == "" || got.ProcessLocator == nil || got.ProcessGeneration == 0 {
			t.Fatalf("read bound launch %v: %+v, error %v", id, got, err)
		}
		return got
	}
	start := func(i int) *heldMergeFoldWorker {
		t.Helper()
		slot := slots[i]
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("launch %s: %v", slot.Key, err)
		}
		bound := read(slot)
		m, unpin, found, err := r.sup.MachineOf(ctx, bound.Claim)
		if err != nil || !found {
			t.Fatalf("load the machine for %s: found %t, error %v", bound.Claim, found, err)
		}
		t.Cleanup(unpin)
		spec := lastLaunch(t, r.rt, bound.Claim)
		if spec.Generation != bound.ProcessGeneration || !reflect.DeepEqual(m.Claim().Locator, bound.ProcessLocator) {
			t.Fatalf("machine and runtime launch for %s do not match its bound generation %d and locator %+v",
				bound.Claim, bound.ProcessGeneration, bound.ProcessLocator)
		}
		if repo := m.Claim().WorkingRepository; repo == nil || repo.String() != repository {
			t.Fatalf("the machine for %s recorded repository %v, want %s", slot.Key, repo, repository)
		}
		if want := snapshot.Attempts[i].Definition.Model; spec.Model != want {
			t.Fatalf("runtime launch for %s selected model %q, want %q", slot.Key, spec.Model, want)
		}
		process, ticks := startFoldSubprocess(t, rt, spec)
		session := "fold-release-" + slot.Key
		r.conns.Register(bound.Claim, fake.NewConn())
		for _, event := range []supervise.Event{
			supervise.RequestRegister{Claim: bound.Claim, Generation: spec.Generation, Session: session, Launcher: true},
			supervise.RequestReady{Claim: bound.Claim, Generation: spec.Generation, Session: session, Launcher: true},
		} {
			if err := m.Handle(ctx, event); err != nil {
				t.Fatalf("handle %T for %s: %v", event, slot.Key, err)
			}
		}
		snapshot.Attempts[i].Launches = []dispatch.WorkflowLaunch{{Number: bound.Launch, Agent: agent, Placement: &client.placement}}
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("deliver %s: %v", slot.Key, err)
		}
		testwait.Returns(t, "the delivery of "+slot.Key, m.Wait)
		active := read(slot)
		if active.Session != session || active.TaskLaunchProof != bound.TaskLaunchProof || active.EndedAt != nil ||
			!reflect.DeepEqual(active.ProcessLocator, bound.ProcessLocator) {
			t.Fatalf("delivery of %s did not retain the exact registration and launch: before %+v, after %+v", slot.Key, bound, active)
		}
		snapshot.Attempts[i].Launches[0].Session = active.Session
		return &heldMergeFoldWorker{runtime: rt, launch: active, process: process, ticks: ticks}
	}

	old := start(0)
	snapshot.Attempts[0].Report = &report.Receipt{ID: uuid.NewString(), Issue: old.launch.Issue, Run: old.launch.Attempt,
		Launch: old.launch.Launch, Session: old.launch.Session, Status: report.Accepted}
	oldMachine, unpinOld, found, err := r.sup.MachineOf(ctx, old.launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the machine of %s: found %t, error %v", old.launch.Claim, found, err)
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: old.launch.Claim, Generation: old.launch.ProcessGeneration},
		supervise.StreamTurnEnd{Claim: old.launch.Claim},
	} {
		if err := oldMachine.Handle(ctx, ev); err != nil {
			t.Fatalf("end the turn of the old task with %T: %v", ev, err)
		}
	}
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatalf("settle the completed task before reusing its named agent: %v", err)
	}
	unpinOld()
	if err := old.running(); err != nil {
		t.Fatalf("the old worker was gone before model replacement: %v", err)
	}
	replacement := start(1)
	if before, after := old.launch, replacement.launch; after.Issue != before.Issue || after.Claim != before.Claim ||
		after.TeamRun != before.TeamRun || after.Task == before.Task || after.Attempt == before.Attempt || after.BindingID == before.BindingID ||
		after.ProcessGeneration <= before.ProcessGeneration || after.ProcessLocator.Incarnation == before.ProcessLocator.Incarnation ||
		replacement.process.command.Process.Pid == old.process.command.Process.Pid {
		t.Fatalf("replacement did not use the original claim with a distinct task, attempt, binding, generation and incarnation: old %+v, new %+v", before, after)
	}
	select {
	case <-old.process.done:
		if old.process.command.ProcessState == nil || !old.process.killed.Load() {
			t.Fatalf("model replacement did not signal and reap the old process: %v", old.process.waitErr)
		}
	default:
		t.Fatal("model replacement left the old process running")
	}
	before := read(slots[0])
	oldExecution := readFoldExecutionEnd(t, st, before)
	bound := old.launch
	bound.ExecutionEndedAt, bound.Settled = oldExecution, true
	if before.EndedAt != nil || oldExecution == nil || !reflect.DeepEqual(before, bound) {
		t.Fatalf("need an observed old process end and a still-unreleased binding of the settled task: old launch %+v, execution end %v", before, oldExecution)
	}
	if err := replacement.running(); err != nil {
		t.Fatalf("replacement was not running before old custody release: %v", err)
	}
	probes, stops, releases := len(r.rt.CallsOf("Probe")), len(r.rt.CallsOf("Stop")), len(r.rt.CallsOf("Release"))
	if err := w.releaseSelectedTask(ctx, snapshot, slots[0]); err != nil {
		t.Fatalf("release the old task while its claim serves the replacement: %v", err)
	}
	afterProbes := r.rt.CallsOf("Probe")[probes:]
	if len(afterProbes) != 1 || !reflect.DeepEqual(afterProbes[0].Locator, *old.launch.ProcessLocator) {
		t.Fatalf("stale release probed %+v, want only the old locator %+v", afterProbes, old.launch.ProcessLocator)
	}
	ended := read(slots[0])
	if client.closed.ClosedAt == nil || ended.EndedAt == nil || ended.EndedAt.Before(client.closed.ClosedAt.Truncate(time.Microsecond)) {
		t.Fatalf("old launch %+v has no durable end after custody closed at %v", ended, client.closed.ClosedAt)
	}
	before.EndedAt = ended.EndedAt
	if execution := readFoldExecutionEnd(t, st, ended); !reflect.DeepEqual(before, ended) ||
		execution == nil || !execution.Equal(*oldExecution) {
		t.Fatalf("old custody release changed its binding or rewrote its measured execution end: launch %+v, execution end %v, want %v",
			ended, execution, oldExecution)
	}
	slots[0].ClosedAt, slots[0].ReleaseID = client.closed.ClosedAt, client.closed.ReleaseID
	if err := w.releaseSelectedTask(ctx, snapshot, slots[0]); err != nil {
		t.Fatalf("replay the old release after it was recorded: %v", err)
	}
	if repeated := read(slots[0]); !reflect.DeepEqual(ended, repeated) || client.closes != 1 {
		t.Fatalf("replay changed the ended launch or made another close: first %+v, repeated %+v, closes %d", ended, repeated, client.closes)
	}
	if len(r.rt.CallsOf("Probe")) != probes+1 || len(r.rt.CallsOf("Release")) != releases {
		t.Fatal("replaying a completed release called the runtime again")
	}
	machine, unpin, found, err := r.sup.MachineOf(ctx, replacement.launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the replacement's machine for the delayed issue close: found %t, error %v", found, err)
	}
	defer unpin()
	if err := machine.Handle(ctx, supervise.RequestIssueClose{
		Claim: old.launch.Claim, ExpectedGeneration: &old.launch.ProcessGeneration,
	}); !errors.Is(err, supervise.ErrIssueCloseSuperseded) {
		t.Fatalf("delayed issue close returned %v, want the old generation refused", err)
	}
	if len(r.rt.CallsOf("Release")) != releases {
		t.Fatal("the delayed issue close reached the replacement's runtime")
	}
	if err := replacement.running(); err != nil {
		t.Fatalf("old release stopped the replacement: %v", err)
	}
	after := read(slots[1])
	current, found, err := st.ClaimOfProject(ctx, r.project, after.Claim)
	if err != nil || !found || current.Generation != after.ProcessGeneration || current.Session != after.Session ||
		!reflect.DeepEqual(current.Locator, after.ProcessLocator) || !current.ProcessEndedAt().IsZero() ||
		len(r.rt.CallsOf("Stop")) != stops || !reflect.DeepEqual(after, replacement.launch) || readFoldExecutionEnd(t, st, after) != nil {
		t.Fatalf("stale release stopped or credited the replacement: before %+v, after %+v, claim generation %d, found %t, error %v",
			replacement.launch, after, current.Generation, found, err)
	}
}

type foldStaleReleaseClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	first, second dispatch.WorkflowTaskSlot
	st            *store.Store
	agent         string
	placement     report.Placement
	closed        dispatch.TaskRelease
	closes        int
}

func (c *foldStaleReleaseClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	slot := c.first
	if attempt == c.second.Attempt {
		slot = c.second
	}
	if issue != custodyTestIssue || attempt != slot.Attempt || number != 1 || binding.TeamRun != slot.TeamRun ||
		binding.ReadinessRevision != slot.ReadinessRevision || binding.AgentKey != c.agent || binding.BindingID == "" ||
		binding.Repository != c.placement.Repository {
		return report.Confirmation{}, fmt.Errorf("the launch confirmation did not use the exact grant: %s/%s/%d %+v", issue, attempt, number, binding)
	}
	id := claim.TaskLaunch{Issue: issue, Task: slot.Key, Attempt: attempt, Launch: number}
	launch, err := c.st.ReadTaskLaunch(ctx, id, slot.TeamRun)
	if err != nil || binding.BindingID != launch.BindingID {
		return report.Confirmation{}, fmt.Errorf("confirm %v using binding %s: stored binding %s, error %v", id, binding.BindingID, launch.BindingID, err)
	}
	return report.Confirmation{Placement: &c.placement, TaskText: boundTaskText(binding)}, nil
}

func (c *foldStaleReleaseClient) CloseTaskRelease(ctx context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	slot := c.first
	if issue != custodyTestIssue || task != slot.Key || input.TeamRun != slot.TeamRun || input.Attempt != slot.Attempt ||
		input.ReleaseID != "" || c.closes != 0 {
		return dispatch.TaskRelease{}, fmt.Errorf("the release did not close exactly the old grant: %s/%s %+v", issue, task, input)
	}
	launch, err := c.st.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: input.Attempt, Launch: 1}, input.TeamRun)
	if err != nil || launch.BindingID == "" || launch.EndedAt != nil {
		return dispatch.TaskRelease{}, fmt.Errorf("close %s/%s: want a confirmed, unreleased launch, got %+v, error %v", issue, task, launch, err)
	}
	at := time.Now()
	c.closes++
	c.closed = dispatch.TaskRelease{Task: task, ReleaseID: uuid.NewString(), ClosedAt: &at,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: launch.Attempt, Number: launch.Launch, BindingID: launch.BindingID}}}
	return c.closed, nil
}
