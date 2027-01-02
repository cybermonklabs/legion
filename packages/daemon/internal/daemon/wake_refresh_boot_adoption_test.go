package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A release boots a daemon over sessions an older plugin runs: an idle managed controller, an
// idle worker between turns of its unfinished task, a registered worker, a worker waiting for a
// person's reply and a worker in a turn. None of them owes work its process has not taken, so the
// boot and the stale-plugin lane's sweeps leave each one its process, its session, its provider
// and its launch, and so does the end of the open turn.
func TestTheBootAdoptsOlderPluginSessionsThatOweNoWorkAndKeepsThemPastTheOpenTurn(t *testing.T) {
	t.Parallel()
	older := api.DaemonAPIVersion() - 1
	if floor := api.TaskPluginFloor(); older < floor {
		t.Fatalf("contract %d is below the task floor %d: this test is of an older plugin the floor pass leaves alone", older, floor)
	}
	r := floorRig(t)
	r.o.orphanSweep = time.Second
	at := r.clock.Now().UTC()
	adopt := func(c supervise.Claim) supervise.Claim {
		c.PluginContract = older
		c.SessionRun = supervise.SessionRun{Backend: runtime.BackendOmp, WorkerModel: "older-provider/older-model"}
		return c
	}
	idle := adopt(r.running(r.issue(1), claim.RoleImplementer, supervise.StateIdle))
	registered := adopt(r.running(r.issue(2), claim.RoleImplementer, supervise.StateRegistered))
	turning := adopt(r.running(r.issue(3), claim.RoleImplementer, supervise.StateWorking))
	turning.Pending = &supervise.Delivery{ID: "outbox:7303", Task: "Implement " + r.issue(3) + ".", Phase: phase.Implementing,
		Generation: 1, QueuedAt: at, DeliveredAt: at, ConfirmedAt: at, Prompted: true}
	waiting := adopt(r.running(r.issue(4), claim.RoleImplementer, supervise.StateIdle))
	controllerAt := pauseRigPodLocator(r.controller(), "controller")
	controllerAt.Sandbox.Container = runtime.ControllerPodContainer
	controller := adopt(supervise.Claim{Token: r.controller(), Project: r.project, Role: claim.RoleController, Generation: 1,
		ServingGeneration: 1, State: supervise.StateIdle, Session: "ses_controller", SessionFile: "/sessions/ses_controller.jsonl",
		Locator: controllerAt, BootTokenHash: supervise.HashBootToken(pauseRigBootToken(r.controller())), LaunchProfile: runtime.RebuiltRoleProfile})
	r.seed(r.root(r.issue(1), phase.Implementing), idle)
	if _, err := r.st.PutClaim(r.ctx, controller); err != nil {
		t.Fatalf("store the older plugin's controller: %v", err)
	}
	r.seed(r.root(r.issue(2), phase.Implementing), registered)
	r.seed(r.root(r.issue(3), phase.Implementing), turning)
	asked := r.root(r.issue(4), phase.AwaitingPerson)
	asked.Awaiting = &record.Awaiting{Ask: "ask-" + r.issue(4)}
	r.seed(asked, waiting)
	adopted := []supervise.Claim{controller, idle, registered, waiting, turning}

	r.boot()
	r.awaitFullSweep()
	kept := func(when string, c supervise.Claim, state supervise.ClaimState) {
		t.Helper()
		r.settled(c.Token)
		got := r.claim(c.Token)
		if got.State != state || got.Generation != c.Generation || got.Locator == nil || got.Locator.Incarnation != c.Locator.Incarnation ||
			got.Session != c.Session || got.SessionFile != c.SessionFile || got.PluginContract != older ||
			got.SessionRun.Backend != c.SessionRun.Backend || got.SessionRun.WorkerModel != c.SessionRun.WorkerModel {
			t.Fatalf("%s, %s is %s at generation %d on %+v, session %q, contract %d, provider %s/%s; want %s at generation %d on %s, session %q, contract %d, provider %s/%s",
				when, c.Token, got.State, got.Generation, got.Locator, got.Session, got.PluginContract, got.SessionRun.Backend, got.SessionRun.WorkerModel,
				state, c.Generation, c.Locator.Incarnation, c.Session, older, c.SessionRun.Backend, c.SessionRun.WorkerModel)
		}
		if launched := r.rt.launchesOf(c.Token); len(launched) != 0 {
			t.Fatalf("%s, %s was launched %d times, want its process kept: an older plugin alone restarts no agent", when, c.Token, len(launched))
		}
		for _, call := range r.rt.CallsOf("Stop") {
			if call.Locator.Claim == c.Token {
				t.Fatalf("%s, the runtime stopped %s's process %+v, want it running", when, c.Token, call.Locator)
			}
		}
	}
	for _, c := range adopted {
		state := c.State
		kept("after the boot and a whole sweep", c, state)
	}

	r.handle(turning.Token, supervise.StreamTurnEnd{Claim: turning.Token, Generation: turning.Generation})
	r.awaitFullSweep()
	for _, c := range adopted {
		state := c.State
		if c.Token == turning.Token {
			state = supervise.StateIdle
		}
		kept("after the open turn ended and a whole sweep", c, state)
	}
}
