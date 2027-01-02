package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestALivingAgentRunKeepsItsTaskAndTurnAfterTheSettingIsRemoved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, "switch-worker")
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	c := machine.Claim()
	c.Locator = agentPodLocator(worker, c.Generation)
	c.Locator.Sandbox.Namespace, c.Locator.Sandbox.Container = "legion-test", runtime.IssuePodContainer
	c.Locator.Incarnation = runtime.SandboxIncarnation(c.Locator.Sandbox.PodUID, c.Generation)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskwayRun(ctx, store.TaskwayRun{Claim: worker, Generation: c.Generation}, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.sup.stop()
	restarted := newIssueRig(t)
	restarted.sup.store, restarted.sup.deps.Store = st, st
	restarted.sup.deps.Specs = r.sup.deps.Specs
	restarted.conns.Register(worker, conn)
	m, release, found, err := restarted.sup.MachineOf(ctx, worker)
	if err != nil || !found {
		t.Fatalf("reload claim: found=%t err=%v", found, err)
	}
	defer release()
	cfg := config.Config{}
	cfg.Runtime.Name = "kubernetes"
	p := plan{project: r.project}
	if err := prepareAgentRuns(ctx, cfg, &p, st, liveClaimsOf(t, st, p.project), quietLogger()); err != nil {
		t.Fatal(err)
	}
	registry := p.agentRegistry
	if registry == nil {
		t.Fatal("boot with the setting off allocated no registry for its recorded living runs")
	}
	if run, held := registry.AgentRun(worker); !held || run.Generation != c.Generation {
		t.Errorf("boot lost living run with setting off: %+v held=%t", run, held)
	}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, restarted.sup.post, st, time.Now, quietLogger())
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: restarted.sup}, agentRuns: runs, agentProgramOf: func(claim.Role) string { return "" }}
	w.claimDurableState(c, c.State)
	if _, held := registry.AgentRun(worker); !held {
		t.Errorf("durable state forgot a living run because its setting changed")
	}
	if got := m.Claim(); got.State != supervise.StateWorking || got.Generation != c.Generation {
		t.Fatalf("restart lost the open turn: state=%s generation=%d", got.State, got.Generation)
	}
	if err := runs.TurnEnded(ctx, worker, c.Locator.Sandbox.PodUID, turnEnd(c.Generation, c.Session, "switch-turn", 1)); err != nil {
		t.Fatalf("open turn lost its answer: %v", err)
	}
	if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker); err != nil {
		t.Fatal(err)
	}
	client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true, Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.runSelectedTask(ctx, client, snapshot, slot, attempt); err != nil {
		t.Fatal(err)
	}
	if len(client.saved) != 1 || m.Claim().Pending != nil {
		t.Errorf("living agent got typed delivery instead of command task: saved=%d pending=%+v", len(client.saved), m.Claim().Pending)
	}
	rows, err := st.TaskProcessLaunches(ctx, worker, c.Generation)
	if err != nil || len(rows) != 1 {
		t.Fatalf("bound launches=%+v err=%v", rows, err)
	}
}

type heldMessageRig struct {
	*issueRig
	w       *workflowRuntime
	token   claim.Token
	machine *supervise.Machine
	conn    *fake.Conn
	runTask func() error
}

func newHeldMessageRig(t *testing.T, checkStart func(context.Context, supervise.Claim) error) heldMessageRig {
	t.Helper()
	ctx := t.Context()
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	command, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: r.project, prompts: composer, commandPrompts: command, appOwners: noAppOwners, agentRole: func(claim.Role) bool { return true }, backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude }}
	st := taskCustodyTestStore(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.CheckProcessStart = st.HasTaskClaim, checkStart
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: "operator-before-switch", Task: "Keep these exact words.", Reason: "the operator supplied this task"}); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, token); err != nil {
		t.Fatal(err)
	}
	client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, projectID: r.project, outbox: &outbox{supervisor: r.sup}, agentProgramOf: everyRoleOnClaudeCode}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true, Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	return heldMessageRig{issueRig: r, w: w, token: token, machine: machine, conn: conn, runTask: func() error {
		return w.runSelectedTask(ctx, client, snapshot, slot, attempt)
	}}
}

func TestAHeldMessageStartsTodaysWayBeforeTheRoleSwitchesToCommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newHeldMessageRig(t, nil)
	token, machine, conn := r.token, r.machine, r.conn
	if err := r.runTask(); err != nil {
		t.Fatal(err)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.AgentProgram != "" {
		t.Fatalf("held message next process=%+v, want one legacy process", calls)
	}
	r.sayReady(token, machine)
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the held operator message", func() bool { return len(conn.Prompts()) == 1 })
	if got := conn.Prompts(); len(got) != 1 || !strings.Contains(got[0].Message, "Keep these exact words.") {
		t.Fatalf("held message not delivered: %+v", got)
	}
	p := machine.Claim().Pending
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: p.ID, AgentInvoked: true}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token}); err != nil {
		t.Fatal(err)
	}
	if c := machine.Claim(); c.Pending != nil || c.Locator != nil || c.State != supervise.StateQueued {
		t.Fatalf("message process did not end cleanly: state=%s pending=%+v locator=%+v", c.State, c.Pending, c.Locator)
	}
	if err := r.runTask(); err != nil {
		t.Fatal(err)
	}
	if c := machine.Claim(); c.Generation != 2 || c.Pending != nil {
		t.Fatalf("next command process: generation=%d pending=%+v", c.Generation, c.Pending)
	}
	starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
	if len(starts) != 2 || starts[1].Spec.AgentProgram != shimwire.AgentProgramClaudeCode {
		t.Fatalf("process after message=%+v, want agent run", starts)
	}
}

func TestAStartForAHeldMessageWhosePodFailsWaitsForAPacedRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the pod of its issue fails"},
		{name: "the pod of its issue failed too often", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldMessageRig(t, func(_ context.Context, c supervise.Claim) error {
				if tc.stopped {
					return fmt.Errorf("start %s: %w, %w", c.Issue, errPodTriesStopped, supervise.ErrLaunchWaits)
				}
				return nil
			})
			r.w.log, r.w.issueReconcileWake = quietLogger(), make(chan struct{}, 1)
			queue, err := newTaskIssueQueue(r.w, issueReads{read: make(chan string, 4)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			queue.life, r.w.taskIssues = t.Context(), queue
			if !tc.stopped {
				r.rt.ScriptSpawn(fake.SpawnResult{Err: fmt.Errorf("%w: its image cannot be pulled", runtime.ErrPodFailed)})
			}

			if err := r.runTask(); err != nil {
				t.Errorf("the start answered the error %v, want none: an error brings the notification of the issue back every second", err)
			}
			if !queue.owesRetry() {
				t.Error("no later read of the issue is owed, want one: nothing else starts the agent for the held message")
			}
			if spawned := len(r.rt.CallsOf("Spawn")); tc.stopped && spawned != 0 {
				t.Errorf("%d processes were started while the daemon starts nothing of the issue, want none", spawned)
			}
			if c := r.machine.Claim(); c.State != supervise.StateQueued || c.Pending == nil {
				t.Errorf("after the failed start the agent is %s with the message %+v, want it queued with its message", c.State, c.Pending)
			}
		})
	}
}
