package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newHeldSweepRig(t *testing.T, roles ...podUpdateRole) (*podUpdateRig, *stalePosts) {
	t.Helper()
	posts := &stalePosts{triggers: map[claim.Token][]string{}}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: posts.note}, roles...)
	return rig, posts
}

func staleIdle(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateIdle, session: true, inPod: true, contract: api.DaemonAPIVersion() - 1}
}

func (r *podUpdateRig) reregistersStale(role claim.Role) {
	r.t.Helper()
	token, generation := r.tokens[role], r.claimOf(role).Generation
	r.handle(role, supervise.StreamHello{Claim: token, Generation: generation})
	r.handle(role, supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses_" + string(role),
		SessionFile: "/sessions/" + string(role) + ".jsonl", CapabilityHash: []byte(role), PluginContract: api.DaemonAPIVersion() - 1})
}

func (r *podUpdateRig) staleSweep() {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	r.s.refreshStalePlugins(r.ctx, claims, "sweep")
}

func (r *podUpdateRig) reportsSettled(role claim.Role) {
	r.t.Helper()
	c := r.claimOf(role)
	r.handle(role, supervise.RequestActivity{Claim: c.Token, Generation: c.Generation, Session: c.Session,
		Activity: claim.SessionActivity{At: r.clock.Now().UTC()}})
}

type fullGate struct{}

func (fullGate) Admit() *supervise.RefreshCredit { return nil }

func (fullGate) Correct(int) {}

func TestATaskThatReachesAHeldIdleRoleWaitsForTheSweepAfterSettlement(t *testing.T) {
	t.Parallel()
	const task = "outbox:42"
	worker := claim.RoleImplementer
	rig, posts := newHeldSweepRig(t, staleIdle(worker))
	rig.reportsBackgroundWork(worker, "async-job")
	rig.reregistersStale(worker)
	rig.handle(worker, supervise.RequestDeliver{Claim: rig.tokens[worker], Task: "implement the plan", ID: task,
		Phase: phase.Implementing, Generation: 1})
	if c := rig.claimOf(worker); c.Pending == nil || c.Pending.ID != task || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the task the idle held role got = %+v, want %s waiting, never taken", c.Pending, task)
	}
	if sent := rig.workers[worker].Prompts(); len(sent) != 0 {
		t.Fatalf("the held role was sent %+v, want its task held back", sent)
	}
	if got := posts.of(rig.tokens[worker]); len(got) != 0 {
		t.Fatalf("the held role's machine took StalePlugin events with the triggers %v, want none", got)
	}
	rig.staleSweep()
	rig.awaitPosted(worker)
	if c := rig.claimOf(worker); c.Generation != 1 || c.State != supervise.StateIdle || len(rig.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the held role is %s at launch %d with %d resumes, want it idle at launch 1 and never relaunched", c.State, c.Generation, len(rig.rt.CallsOf("Resume")))
	}
	if p := rig.claimOf(worker).Pending; p == nil || p.ID != task {
		t.Fatalf("the task after the sweep = %+v, want %s still waiting", p, task)
	}

	held := rig.workers[worker]
	rig.intoPod(worker, podUpdatePod)
	rig.reportsSettled(worker)
	if c := rig.claimOf(worker); c.Generation != 1 || len(rig.launchesOf(worker)) != 0 {
		t.Fatalf("the settled report relaunched the role: generation %d with %d launches", c.Generation, len(rig.launchesOf(worker)))
	}
	if got := posts.of(rig.tokens[worker]); !slices.Equal(got, []string{"sweep"}) {
		t.Fatalf("the settled report added a StalePlugin event: triggers %v, want only the earlier sweep", got)
	}
	rig.staleSweep()
	rig.awaitClaim(worker, "the relaunch the sweep raised", func(c supervise.Claim) bool { return c.Generation == 2 })
	rig.registerInto(worker, podUpdatePod)
	testwait.Eventually(t, "the waiting task to be sent to the relaunched process", func() bool {
		return len(rig.workers[worker].Prompts()) != 0
	})
	if sent := rig.workers[worker].Prompts(); len(sent) != 1 || sent[0].DeliveryID != task {
		t.Fatalf("the relaunched process was sent %+v, want the task %s alone", sent, task)
	}
	if sent := held.Prompts(); len(sent) != 0 {
		t.Fatalf("the held process was sent %+v, want nothing", sent)
	}
	if c := rig.claimOf(worker); c.Generation != 2 || len(rig.launchesOf(worker)) != 1 || len(rig.rt.CallsOf("Resume")) != 1 {
		t.Fatalf("after the sweep the role is at launch %d with %d launches and %d resumes, want launch 2, one launch and one resume",
			c.Generation, len(rig.launchesOf(worker)), len(rig.rt.CallsOf("Resume")))
	}
}

func TestAFullRefreshGatePostsNoClaimWhoseStoredActivityIsSettled(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	first, posts := newHeldSweepRig(t, staleIdle(worker))
	first.sup.deps.ClaimActivity = func(context.Context, claim.Token, uint64) (supervise.ActivityReport, bool, error) {
		return supervise.ActivityReport{}, false, errors.New("the store did not answer within its bound")
	}
	rig := first.restart()
	rig.reportsNothingRunning(worker)
	rig.reregistersStale(worker)
	rig.s.refreshGate = fullGate{}

	rig.staleSweep()
	rig.staleSweep()

	if got := posts.of(rig.tokens[worker]); len(got) != 0 {
		t.Fatalf("the pass posted StalePlugin with triggers %v, want none while its gate is full", got)
	}
	if c := rig.claimOf(worker); c.Generation != 1 || len(rig.launchesOf(worker)) != 0 {
		t.Fatalf("the unadmitted role is at launch %d with %d launches, want launch 1 and no replacement", c.Generation, len(rig.launchesOf(worker)))
	}
}

func TestAHeldRefreshPreservesExplicitProcessLifecycle(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	for _, tc := range []struct {
		name  string
		leave func(rig *podUpdateRig)
		state supervise.ClaimState
	}{
		{name: "the operator's stop", state: supervise.StateQueued, leave: func(rig *podUpdateRig) {
			rig.handle(worker, supervise.RequestStop{Claim: rig.tokens[worker], By: supervise.AskedByOperator})
		}},
		{name: "the daemon ends the session", state: supervise.StateQueued, leave: func(rig *podUpdateRig) {
			rig.handle(worker, supervise.RequestEnd{Claim: rig.tokens[worker], Reason: "the issue left the workflow"})
		}},
		{name: "a relaunch that ends with its pod", state: supervise.StateReady, leave: func(rig *podUpdateRig) { rig.displacedInto(worker, podUpdatePod) }},
		{name: "a retry of the stopped role", state: supervise.StateLaunching, leave: func(rig *podUpdateRig) {
			rig.handle(worker, supervise.RequestStop{Claim: rig.tokens[worker], By: supervise.AskedByOperator})
			rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(rig.tokens[worker], podUpdateIssue, podUpdatePod)})
			rig.handle(worker, supervise.RequestRetry{Claim: rig.tokens[worker]})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newHeldSweepRig(t, staleIdle(worker))
			rig.reportsBackgroundWork(worker, "async-job")
			rig.reregistersStale(worker)

			tc.leave(rig)

			if c := rig.claimOf(worker); c.State != tc.state {
				t.Fatalf("the role is %s, want %s after %s", c.State, tc.state, tc.name)
			}
			if tc.state == supervise.StateQueued && rig.claimOf(worker).Locator != nil {
				t.Fatal("the ended role still records a process")
			}
		})
	}
}

func TestTheStalePluginSweepRefreshesOnlyTheEligibleRole(t *testing.T) {
	t.Parallel()
	rig, _ := newHeldSweepRig(t, readyWorker(claim.RoleReviewer), staleIdle(claim.RoleImplementer))
	rig.reportsNothingRunning(claim.RoleImplementer)

	rig.staleSweep()

	rig.awaitClaim(claim.RoleImplementer, "the settled stale role to be relaunched", func(c supervise.Claim) bool { return c.Generation == 2 })
	if len(rig.launchesOf(claim.RoleReviewer)) != 0 || rig.claimOf(claim.RoleReviewer).Generation != 1 {
		t.Fatal("the current-contract reviewer was replaced")
	}
	if len(rig.launchesOf(claim.RoleImplementer)) != 1 {
		t.Fatalf("the stale implementer has %d launches, want one", len(rig.launchesOf(claim.RoleImplementer)))
	}
}

func TestTheStalePluginSweepPreservesRuntimeExceptions(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) *podUpdateRig
	}{
		{name: "a launch that installs no plugin", rig: func(t *testing.T) *podUpdateRig {
			rig, _ := newHeldSweepRig(t, staleIdle(worker))
			rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{worker: runtime.BackendClaude}
			return rig
		}},
		{name: "a daemon that can relaunch onto no plugin", rig: func(t *testing.T) *podUpdateRig {
			first, _ := newHeldSweepRig(t, staleIdle(worker))
			first.sup.deps.PluginRelaunchable = false
			first.s.plan.pluginRelaunchable = false
			return first.restart()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.rig(t)
			rig.reportsBackgroundWork(worker, "async-job")
			rig.handle(worker, supervise.StreamHello{Claim: rig.tokens[worker], Generation: 1})
			if err := rigMachine(rig, worker).Handle(rig.ctx, supervise.RequestRegister{Claim: rig.tokens[worker], Generation: 1,
				Session: "ses_" + string(worker), SessionFile: "/sessions/" + string(worker) + ".jsonl", CapabilityHash: []byte(worker),
				PluginContract: api.DaemonAPIVersion() - 1}); err != nil {
				t.Fatalf("the stale registration was refused: %v", err)
			}
			for range 2 {
				rig.staleSweep()
			}
			if c := rig.claimOf(worker); c.Generation != 1 || len(rig.launchesOf(worker)) != 0 {
				t.Fatalf("the excluded role is at launch %d with %d launches, want launch 1 and no replacement", c.Generation, len(rig.launchesOf(worker)))
			}
		})
	}
	t.Run("the controller", func(t *testing.T) {
		t.Parallel()
		rig, _ := newHeldSweepRig(t)
		controller := claim.RoleController
		rig.adoptsStaleController()
		rig.reportsBackgroundWork(controller, "async-job")

		rig.staleSweep()
		rig.awaitPosted(controller)

		if c := rig.claimOf(controller); c.Generation != 2 || len(rig.launchesOf(controller)) != 1 {
			t.Fatalf("the controller is at launch %d with %d launches, want launch 2 and one immediate refresh", c.Generation, len(rig.launchesOf(controller)))
		}
	})
}

func (r *podUpdateRig) adoptsStaleController() {
	r.t.Helper()
	token := claim.ControllerToken(podUpdateProject)
	const pod = "5b8e2f14-7c3a-4d91-b6e0-2a9f4c1d7e38"
	c := supervise.Claim{Token: token, Project: podUpdateProject, Role: claim.RoleController, Generation: 1, State: supervise.StateIdle,
		Session: "ses_controller", SessionFile: "/sessions/controller.jsonl", CapabilityHash: []byte(claim.RoleController),
		PluginContract: api.DaemonAPIVersion() - 1,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + podUpdateProject + "-controller", PodUID: pod,
				Container: runtime.ControllerPodContainer, Generation: 1}}}
	if _, err := r.st.PutClaim(r.ctx, c); err != nil {
		r.t.Fatalf("store the controller's claim: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, []supervise.Claim{c}); err != nil {
		r.t.Fatalf("restore the controller's claim: %v", err)
	}
	r.tokens[claim.RoleController] = token
}

func rigMachine(rig *podUpdateRig, role claim.Role) *supervise.Machine {
	rig.t.Helper()
	m, ok := rig.sup.Machine(rig.tokens[role])
	if !ok {
		rig.t.Fatalf("%s is not supervised", role)
	}
	return m
}

func TestAHeldCurrentPhaseWorkerIsNotReplacedByRepeatedSweeps(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	stale := silentWorker(worker)
	stale.contract = api.DaemonAPIVersion() - 1
	rig, _ := newHeldSweepRig(t, stale)
	rig.assigns(worker, silenceEntry)
	rig.goesQuiet(worker)
	rig.reportsBackgroundWork(worker, "async-job")
	for range 3 {
		rig.staleSweep()
		rig.awaitPosted(worker)
	}

	if c := rig.claimOf(worker); c.Generation != 1 || len(rig.launchesOf(worker)) != 0 {
		t.Fatalf("the held worker is at launch %d with %d launches, want launch 1 and no replacement", c.Generation, len(rig.launchesOf(worker)))
	}
}
