package supervise

// The replacement hold's decisions reach the daemon two ways, so that it can tell the owner of a
// held refresh once the hold has lasted past its limit: the machine hands every decision that
// holds the replacement, a turn's included, to its teller (Deps.RefreshHeld), with the claim as it
// holds it then, the task that waits for the replacement on it; and it publishes the hold its last
// decision found on the claim's view while that hold still stands (ClaimView.RefreshHold,
// ClaimView.RefreshHoldGeneration). The decisions themselves, and the line a hold writes once for
// each change of hold, are plugin_hold_test.go's and plugin_hold_paths_test.go's.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// heardHold is one call of the machine's teller: the claim it was handed, the decision, and
// whether its context carried a deadline.
type heardHold struct {
	claim   Claim
	held    RefreshHeld
	bounded bool
}

// holdTeller records every call of the machine's teller (Deps.RefreshHeld).
type holdTeller struct {
	mu    sync.Mutex
	heard []heardHold
}

func (k *holdTeller) tell(ctx context.Context, c Claim, held RefreshHeld) {
	_, bounded := ctx.Deadline()
	k.mu.Lock()
	defer k.mu.Unlock()
	k.heard = append(k.heard, heardHold{claim: c, held: held, bounded: bounded})
}

func (k *holdTeller) calls() []heardHold {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.heard)
}

// wantNothingHeard is a teller no decision called.
func (k *holdTeller) wantNothingHeard(t *testing.T) {
	t.Helper()
	for _, got := range k.calls() {
		t.Errorf("the teller heard the decision %+v, want none: nothing held the replacement", got.held)
	}
}

// toldHoldRig is the hold rig (newHoldRig) with a teller wired into its machine.
func toldHoldRig(t *testing.T, state ClaimState) (*holdRig, *holdTeller) {
	t.Helper()
	r := newHoldRig(t, state)
	teller := &holdTeller{}
	r.m.deps.RefreshHeld = teller.tell
	return r, teller
}

// wantHeard is the teller called n times since it was wired, each time with the decision want for
// the launch the claim records now, handed the claim of that launch in state, under a bound.
func (r *holdRig) wantHeard(teller *holdTeller, n int, want RefreshHeld, state ClaimState) {
	r.t.Helper()
	heard := teller.calls()
	if len(heard) != n {
		r.t.Fatalf("the teller heard %d hold decisions, want %d", len(heard), n)
	}
	generation := r.generation()
	for i, got := range heard {
		held := got.held
		if held.Hold != want.Hold || held.Generation != generation || !sameReport(held.Report, want.Report) || !sameReadErr(held.ReadErr, want.ReadErr) {
			r.t.Errorf("decision %d was told as %+v, want %+v of launch %d", i+1, held, want, generation)
		}
		if c := got.claim; c.Token != r.token || c.Generation != generation || c.State != state {
			r.t.Errorf("decision %d was told with the claim %s of launch %d in %s, want %s of launch %d in %s",
				i+1, c.Token, c.Generation, c.State, r.token, generation, state)
		}
		if !got.bounded {
			r.t.Errorf("decision %d was told with no deadline, want the bound of a store call", i+1)
		}
	}
}

func sameReport(got, want ActivityReport) bool {
	return got.At.Equal(want.At) && got.Background == want.Background && slices.Equal(got.Kinds, want.Kinds)
}

func sameReadErr(got, want error) bool {
	if want == nil {
		return got == nil
	}
	return errors.Is(got, want)
}

// wantPublished is m's view naming hold for the launch its claim records, or no hold and no launch
// for HoldNone.
func (h *harness) wantPublished(m *Machine, hold RefreshHold) {
	h.t.Helper()
	v := m.View()
	var generation uint64
	if hold != HoldNone {
		generation = v.Generation
	}
	if v.RefreshHold != hold || v.RefreshHoldGeneration != generation {
		h.t.Errorf("the view of the claim in %s names the hold %q of launch %d, want %q of launch %d",
			v.State, v.RefreshHold, v.RefreshHoldGeneration, hold, generation)
	}
}

// Every decision that holds a stale claim's replacement is told, one row for each class the rule
// holds by: a turn, background work the process reported running, no report since the claim's
// last turn began, and a report the store could not read. The teller hears the class, the launch
// the hold is for, the report the decision read (none for a turn, whose hold reads the claim
// alone) or the read's error, and the claim as the machine held it, under a bound. The next
// sweep's post, which finds the same hold, is told again: whether a telling is due is the daemon's
// to judge. The view names the hold and its launch after each.
func TestEveryDecisionThatHoldsAStaleRefreshIsToldWithItsClassAndLaunch(t *testing.T) {
	for _, row := range []struct {
		name  string
		state ClaimState
		// held readies what the row's class is read from, and answers the decision the teller
		// must hear, with no launch: the launch is the one the claim records.
		held func(r *holdRig) RefreshHeld
	}{
		{name: "turn", state: StateWorking, held: func(*holdRig) RefreshHeld { return RefreshHeld{Hold: HoldTurn} }},
		{name: "background", state: StateIdle, held: func(r *holdRig) RefreshHeld {
			r.reportActivity("async-job")
			return RefreshHeld{Hold: HoldBackground,
				Report: ActivityReport{At: r.clock.Now(), Background: true, Kinds: []string{"async-job"}}}
		}},
		{name: "unreported", state: StateIdle, held: func(*holdRig) RefreshHeld { return RefreshHeld{Hold: HoldUnreported} }},
		{name: "read-failed", state: StateIdle, held: func(r *holdRig) RefreshHeld {
			r.reportActivity()
			r.store.fail("ClaimActivity", errActivityRead)
			return RefreshHeld{Hold: HoldReadFailed, ReadErr: errActivityRead}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, teller := toldHoldRig(t, row.state)
			want := row.held(r)

			r.pass("sweep")

			r.wantHeard(teller, 1, want, row.state)
			r.wantPublished(r.m, want.Hold)

			r.pass("sweep")

			r.wantHeard(teller, 2, want, row.state)
			r.wantPublished(r.m, want.Hold)
		})
	}
}

// No decision that lets the replacement through, or that never holds, is told, and the view names
// no hold: a process whose report says nothing of its own runs, whose replacement the pass lets
// through to a wake; the project controller, in a turn or not, which keeps its immediate
// relaunch; and the turn of a wake over a claim that records no process, whose launch lets no
// process go.
func TestNoDecisionThatLetsTheReplacementThroughOrNeverHoldsIsTold(t *testing.T) {
	t.Run("settled", func(t *testing.T) {
		r, teller := toldHoldRig(t, StateIdle)
		r.reportActivity()

		r.pass("sweep")

		r.wantWaitingWake(WakePluginRefresh)
		teller.wantNothingHeard(t)
		r.wantPublished(r.m, HoldNone)
	})
	for _, state := range []ClaimState{StateReady, StateWorking} {
		t.Run("controller-"+string(state), func(t *testing.T) {
			h, _ := gatedHarness(t, wakeRate)
			teller := &holdTeller{}
			h.deps.PluginContract, h.deps.RefreshHeld = refreshContract, teller.tell
			c := stalePluginClaim(controllerClaim(), staleContract)
			c.State = state
			if state == StateWorking {
				c.Pending = &Delivery{ID: "delivery-1", Task: controllerStart, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
			}
			controller := h.machineFor(c)
			h.must(RequestSpawn{Claim: h.token})

			h.mustPostTo(controller, StalePlugin{Claim: c.Token, Trigger: "sweep"})

			h.wantStarts(c.Token, 1)
			teller.wantNothingHeard(t)
			h.wantPublished(controller, HoldNone)
		})
	}
	t.Run("no-process", func(t *testing.T) {
		h, _ := refreshRetryArmed(t)
		teller := &holdTeller{}
		h.m.deps.RefreshHeld = teller.tell
		queueAhead(h, 4)
		h.advance(testProbe)
		h.wantWaitingWake(WakePluginRefresh)

		h.advanceToTurn(h.m)

		h.wantStarts(h.token, 2)
		teller.wantNothingHeard(t)
	})
}

// The teller hears the claim as the machine holds it at the decision, so the task that waits for
// the replacement is on it: a task of the claim's issue, which the daemon holds back from the
// stale process (sendPending's staleRefusesClaim), or none where no task waits. What it hears is
// a copy: what the teller does to it reaches no claim of the machine's.
func TestTheTellerHearsTheTaskThatWaitsForTheHeldRefresh(t *testing.T) {
	t.Run("a task waits", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		teller := &holdTeller{}
		r.m.deps.RefreshHeld = func(ctx context.Context, c Claim, held RefreshHeld) {
			teller.tell(ctx, c, held)
			if c.Pending != nil {
				c.Pending.Task = "a task the teller wrote"
			}
		}
		r.queueTask()
		r.reportActivity("async-job")

		r.pass("sweep")

		heard := teller.calls()
		if len(heard) != 1 {
			t.Fatalf("the teller heard %d hold decisions, want one", len(heard))
		}
		if p := heard[0].claim.Pending; p == nil || p.ID != r.task || !p.DeliveredAt.IsZero() {
			t.Errorf("the teller heard the task %+v, want %s, held back unsent", p, r.task)
		}
		if p := r.pending(); p.Task != "review the pull request" {
			t.Errorf("the machine's claim holds the task %q, want the one it was handed: the teller's claim is a copy", p.Task)
		}
	})
	t.Run("no task waits", func(t *testing.T) {
		r, teller := toldHoldRig(t, StateIdle)
		r.reportActivity("async-job")

		r.pass("sweep")

		heard := teller.calls()
		if len(heard) != 1 {
			t.Fatalf("the teller heard %d hold decisions, want one", len(heard))
		}
		if p := heard[0].claim.Pending; p != nil {
			t.Errorf("the teller heard the task %+v, want none: none waits", p)
		}
	})
}

// The view names a hold only while it still stands, and names none once the claim leaves what the
// hold was decided over: a decision over a report that says nothing of its own runs, which lets
// the replacement through; a relaunch of the held process, here after its death, whose new launch
// no decision has held; the operator's suspension, which lets the process go; the end of the turn
// a turn's hold was for, also where the decision it leaves waits for the prompt's result
// (resultPending, afterTurn); and a registration on this daemon's contract, after which nothing
// is stale.
func TestThePublishedHoldEndsWhereTheHoldNoLongerStands(t *testing.T) {
	t.Run("a settled report's decision", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity("async-job")
		r.pass("sweep")
		r.wantPublished(r.m, HoldBackground)
		r.reportActivity()

		r.pass("sweep")

		r.wantWaitingWake(WakePluginRefresh)
		r.wantPublished(r.m, HoldNone)
	})
	t.Run("the relaunch", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		// The process the relaunch starts registers on this daemon's contract (register).
		h.deps.PluginContract = refreshContract
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
		h.reportActivity("async-job")
		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		h.wantPublished(h.m, HoldBackground)

		h.observe(runtime.Gone)

		h.wantPublished(h.m, HoldNone)
		h.relaunched()
		h.wantPublished(h.m, HoldNone)
	})
	t.Run("the operator's suspension", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity("async-job")
		r.pass("sweep")
		r.wantPublished(r.m, HoldBackground)

		r.must(RequestSuspend{Claim: r.token, Reason: "the operator drains the tree", By: SuspendedByOperator})

		r.wantState(StateSuspended)
		r.wantPublished(r.m, HoldNone)
	})
	t.Run("the turn's end", func(t *testing.T) {
		r := newHoldRig(t, StateReady)
		// The task is sent and its prompt acknowledged before the daemon's contract moves, so the
		// turn it starts leaves its result outstanding at the turn's end.
		r.m.deps.PluginContract = r.claim().PluginContract
		r.must(RequestDeliver{Claim: r.token, Task: "implement the plan", Row: 7})
		r.wantPrompts(1)
		r.must(StreamTurnStart{Claim: r.token})
		r.m.deps.PluginContract = refreshContract
		r.pass("sweep")
		r.wantPublished(r.m, HoldTurn)

		r.mustQuiet(StreamTurnEnd{Claim: r.token})

		r.wantState(StateIdle)
		r.wantPublished(r.m, HoldNone)
	})
	t.Run("a registration on this daemon's contract", func(t *testing.T) {
		r := newHoldRig(t, StateWorking)
		r.pass("sweep")
		r.wantPublished(r.m, HoldTurn)

		if err := r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: refreshContract}); err != nil {
			t.Fatalf("the re-registration on this daemon's contract = %v, want it accepted", err)
		}

		r.wantState(StateWorking)
		r.wantPublished(r.m, HoldNone)
	})
}
