//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"runtime/debug"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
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

func (r *heldMergeCloseLive) newFoldProcessRuntime() *heldMergeFoldProcessRuntime {
	t := r.t
	return &heldMergeFoldProcessRuntime{
		composedWorkerRuntime: newComposedWorkerRuntime(r.rt), built: r.built,
		beforeStop: func(ctx context.Context, loc runtime.Locator) { r.checkFoldStop(ctx, t, loc) },
	}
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

func (r *heldMergeCloseLive) bindFoldWorker(rt *heldMergeFoldProcessRuntime, child *heldMergeChild, generation uint64) *heldMergeFoldWorker {
	t := r.t
	t.Helper()
	ctx := t.Context()
	r.requireOpenFoldGrant(child)
	r.board.mu.Lock()
	slot := child.fold.slot
	r.board.mu.Unlock()
	role := claim.Role(slot.Role)
	agent := taskAgentKey(dispatch.WorkflowSnapshot{}, dispatch.WorkflowAttempt{TaskKey: slot.Key})
	token, err := claim.AgentToken(r.project, child.key, claim.Agent(agent))
	if err != nil || generation == 0 {
		t.Fatalf("identify the initial worker for %s at generation %d: %v", child.key, generation, err)
	}
	if c, found, err := r.st.ClaimOfProject(ctx, r.project, token); err != nil || found {
		t.Fatalf("seed a new worker for %s: existing claim %s, found %t, error %v", child.key, c.Token, found, err)
	}
	if rows, err := r.st.TaskLaunches(ctx, child.key, slot.Key); err != nil || len(rows) != 0 {
		t.Fatalf("seed the first launch of %s/%s: found %d existing launches, error %v", child.key, slot.Key, len(rows), err)
	}
	spec := runtime.SpawnSpec{Claim: token, Project: r.project, Tree: r.key, Issue: child.key, Role: role, Generation: generation}
	loc, err := rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("start the runtime launch for %s: %v", token, err)
	}
	if err := loc.Validate(); err != nil || loc.Claim != token {
		t.Fatalf("runtime locator for %s = %+v, error %v", token, loc, err)
	}
	process, ticks := startFoldSubprocess(t, rt, spec)
	session := "fold-worker-" + uuid.NewString()
	if err := r.st.AdmitTaskClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: r.key, Issue: child.key, Role: role,
		Generation: generation, State: supervise.StateReady, Locator: &loc, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion(),
	}); err != nil {
		t.Fatalf("seed %s's initial live claim: %v", token, err)
	}
	id := claim.TaskLaunch{Issue: child.key, Task: slot.Key, Attempt: slot.Attempt, Launch: 1}
	reserved, err := r.st.ReserveTaskLaunch(ctx, id, slot.TeamRun, token)
	if err != nil || reserved.BindingID == "" {
		t.Fatalf("reserve %s/%s attempt %s launch %d: binding %q, error %v",
			id.Issue, id.Task, id.Attempt, id.Launch, reserved.BindingID, err)
	}
	if err := r.st.BindTaskProcess(ctx, reserved, generation); err != nil {
		t.Fatalf("bind %s's launch to generation %d: %v", token, generation, err)
	}
	if err := r.st.RecordTaskSession(ctx, reserved, session); err != nil {
		t.Fatalf("bind %s's launch to its session: %v", token, err)
	}
	launch, err := r.st.ReadTaskLaunch(ctx, id, slot.TeamRun)
	if err != nil || launch.TaskLaunch != id || launch.TaskLaunchProof != reserved.TaskLaunchProof || launch.Claim != token ||
		launch.Session != session || launch.ProcessGeneration != generation || !reflect.DeepEqual(launch.ProcessLocator, &loc) || launch.EndedAt != nil {
		t.Fatalf("read back the initial binding for %s at generation %d and locator %+v: %+v, error %v", token, generation, loc, launch, err)
	}
	worker := &heldMergeFoldWorker{child: child, runtime: rt, launch: launch, process: process, ticks: ticks,
		confirmed: dispatch.WorkflowLaunch{Number: id.Launch, Session: session, Agent: agent,
			Placement: &report.Placement{Workspace: "issue", PlaceKey: child.key, Repository: liveRepo}}}
	r.board.mu.Lock()
	child.fold.worker = worker
	r.board.mu.Unlock()
	r.requireFoldWorkerLive(worker)
	r.note("read back %s task %s attempt %s launch %d binding %s on pid %d, generation %d, incarnation %s",
		id.Issue, id.Task, id.Attempt, id.Launch, launch.BindingID, process.command.Process.Pid, generation, loc.Incarnation)
	return worker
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

func (r *heldMergeCloseLive) checkFoldStop(ctx context.Context, t *testing.T, loc runtime.Locator) {
	r.board.mu.Lock()
	var worker *heldMergeFoldWorker
	var closed bool
	for _, child := range []*heldMergeChild{r.missedFold, r.folded} {
		if w := child.fold.worker; w != nil && composedProcessOf(*w.launch.ProcessLocator) == composedProcessOf(loc) {
			worker, closed = w, child.fold.slot.ClosedAt != nil
			break
		}
	}
	r.board.mu.Unlock()
	if worker == nil {
		return
	}
	select {
	case <-worker.process.done:
		return
	default:
	}
	var custodyEnd, executionEnd *time.Time
	launch := worker.launch
	err := r.st.Pool().QueryRow(ctx, `select ended_at, execution_ended_at from task_agent_launches
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4 and binding_id = $5::uuid and team_run = $6::uuid`,
		launch.Issue, launch.Task, launch.Attempt, launch.Launch, launch.BindingID, launch.TeamRun).Scan(&custodyEnd, &executionEnd)
	if !closed || custodyEnd != nil || executionEnd != nil || err != nil {
		t.Errorf("before stopping pid %d for %s: Dispatch custody closed = %t, durable custody end = %v, execution end = %v, read error = %v\n%s",
			worker.process.command.Process.Pid, launch.Issue, closed, custodyEnd, executionEnd, err, debug.Stack())
	}
}

func (r *heldMergeCloseLive) readFoldWorker(w *heldMergeFoldWorker) (store.SavedTaskLaunch, *time.Time) {
	r.t.Helper()
	ctx, want := r.t.Context(), w.launch
	got, err := r.st.ReadTaskLaunch(ctx, want.TaskLaunch, want.TeamRun)
	if err != nil || got.TaskLaunch != want.TaskLaunch || got.TaskLaunchProof != want.TaskLaunchProof || got.Claim != want.Claim ||
		got.Session != want.Session || got.ProcessGeneration != want.ProcessGeneration || !reflect.DeepEqual(got.ProcessLocator, want.ProcessLocator) {
		r.fails("fold-worker-binding", "read %+v, error %v, want original task/process binding %+v", got, err, want)
	}
	return got, readFoldExecutionEnd(r.t, r.st, got)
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

func (r *heldMergeCloseLive) requireFoldWorkerLive(w *heldMergeFoldWorker) {
	r.t.Helper()
	if err := w.running(); err != nil {
		r.fails("fold-worker-alive", "%s generation %d: %v", w.launch.Claim, w.launch.ProcessGeneration, err)
	}
	got, executionEnded := r.readFoldWorker(w)
	if got.EndedAt != nil || executionEnded != nil {
		r.fails("fold-worker-no-end-credit", "the live worker of %s attempt %s launch %d has custody end %v and execution end %v",
			got.Issue, got.Attempt, got.Launch, got.EndedAt, executionEnded)
	}
	ctx := r.t.Context()
	c, found, err := r.st.ClaimOfProject(ctx, r.project, got.Claim)
	if err != nil || !found || c.Generation != got.ProcessGeneration || c.Session != got.Session ||
		!reflect.DeepEqual(c.Locator, got.ProcessLocator) || !c.ProcessEndedAt().IsZero() {
		r.fails("fold-worker-live-claim", "claim %s: found %t, state %s, session %q, generation %d, locator %+v, end %s, error %v",
			got.Claim, found, c.State, c.Session, c.Generation, c.Locator, c.ProcessEndedAt(), err)
	}
	seen, err := w.runtime.Probe(ctx, *got.ProcessLocator)
	if err != nil || seen.Kind != runtime.Alive {
		r.fails("fold-worker-probe-alive", "probe %s generation %d: %+v, error %v", got.Claim, got.ProcessGeneration, seen, err)
	}
}

func (r *heldMergeCloseLive) requireFoldWorkerReleased(w *heldMergeFoldWorker) {
	r.t.Helper()
	r.requireClosedFoldGrant(w.child)
	r.board.mu.Lock()
	closed := *w.child.fold.slot.ClosedAt
	r.board.mu.Unlock()
	var got store.SavedTaskLaunch
	var executionEnded *time.Time
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got, executionEnded = r.readFoldWorker(w)
		return got.EndedAt != nil && executionEnded != nil
	}) {
		r.fails("fold-worker-durable-end", "%s attempt %s launch %d has custody end %v and execution end %v after the grant closed",
			got.Issue, got.Attempt, got.Launch, got.EndedAt, executionEnded)
	}
	select {
	case <-w.process.done:
		if w.process.command.ProcessState == nil || !w.process.killed.Load() {
			r.fails("fold-worker-reaped", "the runtime did not signal and reap pid %d: %v", w.process.command.Process.Pid, w.process.waitErr)
		}
	default:
		r.fails("fold-worker-reaped", "the launch end was credited while pid %d was still running", w.process.command.Process.Pid)
	}
	seen, err := w.runtime.Probe(r.t.Context(), *got.ProcessLocator)
	if err != nil || seen.Kind != runtime.Gone {
		r.fails("fold-worker-probe-gone", "probe %s generation %d: %+v, error %v", got.Claim, got.ProcessGeneration, seen, err)
	}
	if closed = closed.Truncate(time.Microsecond); got.EndedAt.Before(closed) || executionEnded.Before(closed) ||
		!w.ended.IsZero() && !w.ended.Equal(*got.EndedAt) {
		r.fails("fold-worker-end-after-close", "grant closed %s, custody ended %s, execution ended %s, custody end on the first read %s",
			closed, got.EndedAt, executionEnded, w.ended)
	}
	w.ended = *got.EndedAt
	r.note("read back: %s attempt %s launch %d ended after custody closed, and pid %d was reaped",
		got.Issue, got.Attempt, got.Launch, w.process.command.Process.Pid)
}

func (r *heldMergeCloseLive) requireFoldSiblingLive(old, sibling *heldMergeFoldWorker) {
	r.t.Helper()
	if old.launch.Issue == sibling.launch.Issue || old.launch.Claim == sibling.launch.Claim || old.launch.TeamRun == sibling.launch.TeamRun ||
		old.launch.Attempt == sibling.launch.Attempt || old.launch.BindingID == sibling.launch.BindingID ||
		old.launch.ProcessGeneration == sibling.launch.ProcessGeneration || old.launch.ProcessLocator.Incarnation == sibling.launch.ProcessLocator.Incarnation ||
		old.process.command.Process.Pid == sibling.process.command.Process.Pid {
		r.fails("fold-sibling-distinct", "folded launch %+v and sibling launch %+v do not identify independent workers", old.launch, sibling.launch)
	}
	r.requireOpenFoldGrant(sibling.child)
	r.requireFoldWorkerLive(sibling)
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
			supervise.RequestRegister{Claim: bound.Claim, Generation: spec.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: r.sup.deps.PluginContract},
			supervise.RequestReady{Claim: bound.Claim, Generation: spec.Generation, Session: session},
		} {
			if err := m.Handle(ctx, event); err != nil {
				t.Fatalf("handle %T for %s: %v", event, slot.Key, err)
			}
		}
		if err := m.Handle(ctx, supervise.StreamAnswered{Claim: bound.Claim, Generation: spec.Generation, Model: spec.Model}); err != nil {
			t.Fatalf("record %s's running model: %v", slot.Key, err)
		}
		if model := m.LastAnswer().Model; model != spec.Model {
			t.Fatalf("%s answered with model %q, want %q", slot.Key, model, spec.Model)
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
	pending := oldMachine.View().Claim.Pending
	if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != old.launch.TaskLaunch {
		t.Fatalf("the old worker holds the delivery %+v, want the one of its launch %+v", pending, old.launch.TaskLaunch)
	}
	conn, registered := r.conns.Conn(old.launch.Claim)
	oldConn, isFake := conn.(*fake.Conn)
	if !registered || !isFake {
		t.Fatalf("the old worker's connection is %T (registered %t), want the fake connection the test registered", conn, registered)
	}
	var send string
	for _, p := range oldConn.Prompts() {
		if p.DeliveryID == pending.ID {
			send = p.SendID
		}
	}
	if send == "" {
		t.Fatalf("the old worker's connection carried no prompt of the delivery %s: %+v", pending.ID, oldConn.Prompts())
	}
	generation := old.launch.ProcessGeneration
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: old.launch.Claim, DeliveryID: pending.ID},
		supervise.StreamTurnEnd{Claim: old.launch.Claim, Number: 1, Generation: generation},
		supervise.StreamPromptResult{Claim: old.launch.Claim, DeliveryID: pending.ID, SendID: send, AgentInvoked: true,
			Status: "completed", Generation: generation},
	} {
		if err := oldMachine.Handle(ctx, ev); err != nil {
			t.Fatalf("end the turn of the old task with %T: %v", ev, err)
		}
	}
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatalf("settle the completed task before reusing its named agent: %v", err)
	}
	if held := oldMachine.View().Claim.Pending; held != nil {
		t.Fatalf("settling kept the old task's delivery %+v: the old worker's turn end or prompt result did not take effect", held)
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
	scope, found, err := st.ReadExecutionScope(ctx, old.launch.Claim, generation)
	if err != nil || !found || scope.Claim != old.launch.Claim || scope.Generation != generation ||
		!reflect.DeepEqual(scope.Locator, old.launch.ProcessLocator) || scope.EndKind != runtime.ScopeLocalEnded ||
		!scope.EndedAt.Equal(*oldExecution) {
		t.Fatalf("old worker's scope = %+v, found %t, error %v, want its exact process end at %v", scope, found, err, oldExecution)
	}
	if err := replacement.running(); err != nil {
		t.Fatalf("replacement was not running before old custody release: %v", err)
	}
	probes, stops, releases := len(r.rt.CallsOf("Probe")), len(r.rt.CallsOf("Stop")), len(r.rt.CallsOf("Release"))
	rt.beforeStop = func(_ context.Context, loc runtime.Locator) {
		t.Errorf("release asked to stop %+v after the old worker's scope ended", loc)
	}
	if err := w.releaseSelectedTask(ctx, snapshot, slots[0]); err != nil {
		t.Fatalf("release the old task while its claim serves the replacement: %v", err)
	}
	if len(r.rt.CallsOf("Probe")) != probes || len(r.rt.CallsOf("Stop")) != stops || len(r.rt.CallsOf("Release")) != releases {
		t.Fatal("release called the runtime despite the old worker's recorded scope end")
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
	if len(r.rt.CallsOf("Probe")) != probes || len(r.rt.CallsOf("Stop")) != stops || len(r.rt.CallsOf("Release")) != releases {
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
	return report.Confirmation{Placement: &c.placement}, nil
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
