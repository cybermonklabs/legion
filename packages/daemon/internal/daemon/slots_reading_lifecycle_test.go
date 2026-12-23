package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// onItsWayMachine drives the real supervisor over the row's own Postgres store. All events and
// collaborators here exist before the lifetime fix, so the rows also run against the earlier
// reader: their negative control is a wrong served slot state or time, not a missing field.
// Its clock starts an hour before the state read, and its pacer's burst is spent through the
// public API, so a launch raised at T0 waits until T1 without a wall-clock wait.
type onItsWayMachine struct {
	r     *onItsWayRig
	m     *supervise.Machine
	clock *heldClock
	rt    *fake.Runtime
	st    *onItsWayStore
	deps  supervise.Deps
	stop  context.CancelFunc
}

// onItsWayStore injects a refusal at the actual lifecycle or take-back write boundary. Every
// successful call uses the row's real store; no read or write fabricates a slots-reading fact.
type onItsWayStore struct {
	supervise.Store
	launchErr   error
	deliveryErr error
}

func (s *onItsWayStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.launchErr != nil {
		return s.launchErr
	}
	return s.Store.CheckLaunch(ctx, c)
}

func (s *onItsWayStore) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	if s.deliveryErr != nil {
		return s.deliveryErr
	}
	return s.Store.PutDelivery(ctx, token, d)
}

func (s *onItsWayStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if s.deliveryErr != nil {
		return false, s.deliveryErr
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (r *onItsWayRig) machine(role claim.Role, state supervise.ClaimState, shape func(*supervise.Claim)) *onItsWayMachine {
	r.t.Helper()
	c := r.claim(role, state, r.before(2*time.Hour), func(c *supervise.Claim) {
		c.LastTurnStart, c.LastTurnEnd = r.before(2*time.Hour), r.before(150*time.Minute)
		if state != supervise.StateWorking {
			c.LastTurnEnd = r.before(90 * time.Minute)
		}
		c.SessionFile, c.PluginContract = "/sessions/"+string(role)+".jsonl", 24
		c.Step.TurnStartedAt = c.LastTurnStart
		if shape != nil {
			shape(c)
		}
	})
	m := &onItsWayMachine{r: r, clock: &heldClock{at: r.before(time.Hour)}, rt: fake.NewRuntime(),
		st: &onItsWayStore{Store: r.st}}
	m.rt.Now = m.clock.Now
	m.deps = supervise.Deps{Runtime: m.rt, Conns: fake.NewConns(), Store: m.st, Specs: outboxSpecs{}, Clock: m.clock,
		Log: quietLogger(), PluginContract: 24, PluginRelaunchable: true,
		ClaimActivity: r.st.ClaimActivity,
		Limits:        supervise.Limits{LaunchFailures: 6, PromptFailures: 3, PromptRetires: 3},
		Timeouts: supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second,
			Probe: time.Hour, Stop: time.Second, LaunchBackoff: time.Millisecond}}
	m.open(c)
	r.t.Cleanup(func() { m.stop(); testwait.Returns(r.t, "the machine's decisions in flight to end", m.m.Wait) })
	return m
}

func (h *onItsWayMachine) open(c supervise.Claim) {
	h.r.t.Helper()
	h.deps.WakePace = wakePaceOf(wakepace.New(testWakeRate, testWakeBurst, nil), h.clock)
	if _, out := h.deps.WakePace.Pacer.Join(wakepace.Second).Let(); !out {
		h.r.t.Fatal("the fresh bucket did not let its burst out")
	}
	ctx, cancel := context.WithCancel(h.r.ctx)
	h.stop = cancel
	var err error
	h.m, err = supervise.NewMachine(ctx, h.deps, c)
	h.r.must("the holder's machine", err)
}

func (h *onItsWayMachine) restart() {
	h.r.t.Helper()
	h.stop()
	testwait.Returns(h.r.t, "the machine's decisions in flight to end", h.m.Wait)
	c, found, err := h.r.st.ReadClaim(h.r.ctx, h.m.Claim().Token)
	h.r.must("the claim at restart", err)
	if !found {
		h.r.t.Fatal("the restart found no claim")
	}
	h.open(c)
}

func (h *onItsWayMachine) handle(ev supervise.Event) {
	h.r.t.Helper()
	h.r.must("the lifecycle event", h.m.Handle(h.r.ctx, ev))
}

func (h *onItsWayMachine) observe(kind runtime.ObservationKind, shape func(*runtime.Observation)) {
	h.r.t.Helper()
	c := h.m.Claim()
	if c.Locator == nil {
		h.r.t.Fatalf("cannot report %s: the claim records no process", kind)
	}
	o := runtime.Observation{Locator: *c.Locator, Kind: kind, At: h.clock.Now()}
	if shape != nil {
		shape(&o)
	}
	h.handle(supervise.RuntimeObservation{Observation: o})
}

func (h *onItsWayMachine) parked() {
	h.r.t.Helper()
	if w := h.m.View().WakeWaiting; w == nil {
		h.r.t.Fatal("the replacement raised no paced wake")
	}
}

// runWake advances only the held clock and fires the pacer's and the machine's timers at the
// due moment. The pacer's let-out can bind a second timer at that same moment.
func (h *onItsWayMachine) runWake() {
	h.r.t.Helper()
	w := h.m.View().WakeWaiting
	if w == nil {
		h.r.t.Fatal("the claim has no paced launch to run")
	}
	h.clock.advance(max(0, w.At.Sub(h.clock.Now())))
	for h.clock.fireAt(w.At) != 0 {
	}
}

func (r *onItsWayRig) wantSlot(stage, want string, since time.Time) {
	r.t.Helper()
	slot, reading := r.slot()
	if slot == nil || slot.State != want || slot.Since == nil || !slot.Since.Equal(since) {
		r.t.Fatalf("%s: %s's slot = %+v, want %s since %s", stage, onItsWayHolder, slot, want, since.Format(time.RFC3339Nano))
	}
	if reading == nil {
		r.t.Fatal("the state carries no admission.slots")
	}
	counts := map[string]int{"working": reading.Working.Count, "stopped": reading.Stopped.Count, "idle": reading.Idle.Count}
	if reading.InUse != 1 || counts[want] != 1 {
		r.t.Fatalf("%s: admission.slots = %+v, want its one holder %s", stage, reading, want)
	}
}

func displacedObservation(o *runtime.Observation) { o.Displaced = true }

func outsideObservation(o *runtime.Observation) { o.EndReading = runtime.PodEndNotOurs }

// deathWithRefusedLaunch ends the process but raises no launch. CheckLaunch refuses before the
// wake gate, leaving an unconfirmed task independently owed where the take-back succeeded.
// That case uses displacement, which leaves operational turn times open, so the earlier reader
// dates the holder by the dead turn rather than by the task's original queue time.
func deathWithRefusedLaunch(state supervise.ClaimState, task bool) func(*onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		queued := r.before(150 * time.Minute)
		h := r.machine(claim.RoleImplementer, state, func(c *supervise.Claim) {
			if task {
				taskQueuedAt(queued)(c)
				c.Pending.ConfirmedAt = c.LastTurnStart
			}
		})
		end := h.m.Claim().LastTurnEnd
		refusal := errors.New("the tree lifecycle cannot grant this launch")
		h.st.launchErr = refusal
		c := h.m.Claim()
		err := h.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator,
			Kind: runtime.Gone, At: h.clock.Now(), Displaced: task}})
		if !errors.Is(err, refusal) {
			r.t.Fatalf("the relaunch answered %v, want %v", err, refusal)
		}
		if h.m.View().WakeWaiting != nil || len(h.rt.CallsOf("Resume")) != 0 {
			r.t.Fatal("the lifecycle-refused relaunch queued or started a process")
		}
		if task {
			stored, found, err := r.st.ReadClaim(r.ctx, c.Token)
			r.must("the task after its take-back", err)
			if !found || stored.Pending == nil || !stored.Pending.ConfirmedAt.IsZero() || !stored.Pending.QueuedAt.Equal(queued) {
				r.t.Fatalf("the take-back did not leave its original task owed: %+v", stored.Pending)
			}
			return "working", queued
		}
		if state == supervise.StateWorking {
			end = h.clock.Now()
		}
		return "idle", end
	}
}

func goneUnderReplacement(kind string, verdict runtime.ObservationKind) func(*onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		role, state := claim.RoleImplementer, supervise.StateWorking
		if kind == "plugin" || kind == "reviewer" {
			state = supervise.StateIdle
		}
		if kind == "reviewer" {
			role = claim.RoleReviewer
		}
		queued := r.before(150 * time.Minute)
		h := r.machine(role, state, func(c *supervise.Claim) {
			if kind == "plugin" {
				c.PluginContract = 23
				// This task was already owed when the replacement was raised.
				c.Pending = &supervise.Delivery{
					ID: "outbox:marked-work", Task: "continue the plan", Generation: c.Generation,
					QueuedAt: queued, MinPluginContract: 24,
				}
			}
		})
		raised := h.clock.Now()
		c := h.m.Claim()
		switch kind {
		case "repoint":
			h.observe(runtime.StaleAddress, nil)
		case "stall":
			h.handle(supervise.StallBackstop{Claim: c.Token, Bound: time.Minute,
				Deadline: c.Step.LastStep().Add(time.Minute), Step: c.Step})
		case "plugin":
			h.handle(supervise.StalePlugin{Claim: c.Token, Trigger: "sweep"})
			if wake := h.m.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakePluginRefresh {
				r.t.Fatalf("the marked task's wake = %+v, want a parked plugin refresh", wake)
			}
		case "reviewer":
			h.handle(supervise.ReviewHeadMoved{Claim: c.Token, Generation: c.Generation, Head: "new-head"})
		}
		h.parked()
		h.clock.advance(time.Minute)
		h.observe(verdict, nil)
		h.clock.advance(time.Minute)
		h.observe(verdict, nil)
		h.parked()
		if kind == "plugin" {
			stored, found, err := r.st.ReadClaim(r.ctx, c.Token)
			r.must("the plugin refresh's stored process end and launch time", err)
			if !found || stored.ProcessEndedAt().IsZero() || !stored.OwedStartSince().Equal(raised) {
				r.t.Fatalf("the reports lost the refresh's original raise: ended %v, owed since %v, want %v",
					stored.ProcessEndedAt(), stored.OwedStartSince(), raised)
			}
			// The older task dates the slot; the launch keeps its own time.
			return "working", queued
		}
		return "working", raised
	}
}

func takeBackRefusedBeforeStart(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, func(c *supervise.Claim) {
		taskQueuedAt(r.before(150 * time.Minute))(c)
		c.Pending.ConfirmedAt = c.LastTurnStart
	})
	end := h.m.Claim().LastTurnEnd
	// A delivery outage is owed, not RowRefused: the separate claim write can still record the
	// observed end, while the failed take-back leaves the delivery confirmed and raises no start.
	refusal := errors.New("the delivery store could not write the take-back")
	h.st.deliveryErr = refusal
	c := h.m.Claim()
	if err := h.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator,
		Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, refusal) {
		r.t.Fatalf("the take-back answered %v, want %v", err, refusal)
	}
	if h.m.View().WakeWaiting != nil || len(h.rt.CallsOf("Resume")) != 0 {
		r.t.Fatal("a refused take-back queued or started a relaunch")
	}
	stored, found, err := r.st.ReadClaim(r.ctx, c.Token)
	r.must("the claim after its refused take-back", err)
	if !found || !stored.LastTurnEnd.Equal(end) || stored.Pending == nil || stored.Pending.ConfirmedAt.IsZero() {
		r.t.Fatalf("the refused take-back moved the operational turn end or confirmation: %+v", stored)
	}
	return "idle", h.clock.Now()
}

func restartRefusedAtTurn(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	h.observe(runtime.StaleAddress, nil)
	h.clock.advance(time.Minute)
	h.observe(runtime.Gone, nil)
	end := h.clock.Now()
	h.st.launchErr = treelifecycle.ErrCleanupReserved
	h.runWake()
	if h.m.View().WakeWaiting != nil || len(h.rt.CallsOf("Resume")) != 0 {
		r.t.Fatal("the lifecycle-refused turn left a launch queued or started")
	}
	return "idle", end
}

func falseDeathRestoresTurn(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	start := h.m.Claim().LastTurnStart
	h.observe(runtime.Gone, nil)
	budgets := h.m.Claim().Budgets
	h.clock.advance(time.Minute)
	h.observe(runtime.Alive, nil)
	if h.m.View().WakeWaiting != nil {
		r.t.Fatal("the false death's own relaunch still waits")
	}
	if got := h.m.Claim().Budgets; got.Deaths != budgets.Deaths || got.LaunchFailures != 0 {
		r.t.Fatalf("the running report changed deaths or kept launch failures: %+v after %+v", got, budgets)
	}
	return "working", start
}

func independentReplacementSurvivesRunning(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
	raised, end := h.clock.Now(), h.m.Claim().LastTurnEnd
	h.observe(runtime.StaleAddress, nil)
	h.clock.advance(time.Minute)
	h.observe(runtime.Gone, nil)
	h.clock.advance(time.Minute)
	h.observe(runtime.Alive, nil)
	h.parked()
	r.wantSlot("running again under its independent replacement", "idle", end)
	h.clock.advance(time.Minute)
	h.observe(runtime.Gone, nil)
	return "working", raised
}

func displacedRestartKeepsTime(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	raised := h.clock.Now()
	h.observe(runtime.Gone, displacedObservation)
	h.parked()
	h.restart()
	h.clock.advance(time.Second)
	h.observe(runtime.Gone, nil)
	h.parked()
	r.wantSlot("after the displacement restart", "working", raised)
	h.clock.advance(time.Second)
	h.observe(runtime.NotRecordedProcess, nil)
	if got := h.m.Claim().Budgets; got != (supervise.Budgets{}) {
		r.t.Fatalf("the restarted daemon charged the known displacement: %+v", got)
	}
	return "working", raised
}

func failedStartKeepsTime(kind string) func(*onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
		raised := h.clock.Now()
		h.observe(runtime.Gone, displacedObservation)
		h.parked()
		switch kind {
		case "runtime":
			h.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the runtime refused this start")})
		case "pod":
			h.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrAwaitingPodRound})
		case "session":
			h.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionStore})
		}
		h.runWake()
		c := h.m.Claim()
		if c.State != supervise.StateLaunching || len(h.rt.CallsOf("Resume")) == 0 {
			r.t.Fatalf("the paced %s start was not tried: %+v", kind, c)
		}
		if kind != "runtime" {
			r.wantSlot("waiting for "+kind, "working", raised)
			h.clock.advance(time.Minute)
			h.clock.fire(time.Minute)
		}
		return "working", raised
	}
}

func liveReplacementRestartDatesLaterDeath(state supervise.ClaimState) func(*onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		h := r.machine(claim.RoleImplementer, state, nil)
		c := h.m.Claim()
		live, since := "idle", c.LastTurnEnd
		if state == supervise.StateWorking {
			live, since = "working", c.LastTurnStart
		}
		h.observe(runtime.StaleAddress, nil)
		h.parked()
		h.clock.advance(time.Minute)
		h.restart()
		r.wantSlot("the original process is still live after restart", live, since)
		h.observe(runtime.Gone, nil)
		h.parked()
		return "working", h.clock.Now()
	}
}

func canceledLiveReplacementDoesNotDateLaterWork(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
	start := h.m.Claim().LastTurnStart
	h.observe(runtime.StaleAddress, nil)
	h.st.launchErr = treelifecycle.ErrCleanupReserved
	h.runWake()
	if h.m.View().WakeWaiting != nil {
		r.t.Fatal("the refused replacement still waits")
	}
	h.st.launchErr = nil
	h.restart()
	r.wantSlot("the live turn after its replacement was canceled", "working", start)
	h.observe(runtime.Gone, nil)
	h.parked()
	return "working", h.clock.Now()
}

// A backstop's parked replacement is lost at restart once the process has ended its turn.
// Neither a later death nor an independent launch answers that forgotten start.
func forgottenStallReplacementDoesNotDateLaterWork(verdict runtime.ObservationKind) func(*onItsWayRig) (string, time.Time) {
	return func(r *onItsWayRig) (string, time.Time) {
		h := r.machine(claim.RoleImplementer, supervise.StateWorking, nil)
		c := h.m.Claim()
		h.handle(supervise.StallBackstop{Claim: c.Token, Bound: time.Minute,
			Deadline: c.Step.LastStep().Add(time.Minute), Step: c.Step})
		h.parked()
		h.clock.advance(time.Minute)
		h.handle(supervise.StreamToolStep{Claim: c.Token, Tool: "bash", CallID: "resumed-turn"})
		h.handle(supervise.StreamTurnEnd{Claim: c.Token})
		end := h.clock.Now()
		r.wantSlot("the process resumed and ended its turn under the backstop park", "idle", end)
		h.restart()
		r.wantSlot("the restart forgot the backstop park", "idle", end)
		h.clock.advance(time.Minute)
		raised := h.clock.Now()
		h.observe(verdict, nil)
		return "working", raised
	}
}

func parkedDeathRelaunchSurvivesStoreOutage(r *onItsWayRig) (string, time.Time) {
	h := r.machine(claim.RoleImplementer, supervise.StateIdle, nil)
	raised := h.clock.Now()
	h.observe(runtime.Gone, nil)
	h.parked()
	h.st.launchErr = errors.New("the store did not answer the parked relaunch's lifecycle check")
	h.runWake()
	r.wantSlot("the lifecycle store did not answer at the wake's turn", "working", raised)
	h.st.launchErr = nil
	h.clock.advance(time.Minute)
	h.observe(runtime.Gone, nil)
	return "working", raised
}
