package daemon

// The before-merge kept-place proof. Every controller operation uses the real controller routes
// under a registered controller's grant; runtime deaths enter through fake.Runtime.Emit and the
// daemon's Observe loop. Ordering assertions precede assertions about new log fields, so frozen
// main fails because later wakes overtake a restarted launch, not because a log key is missing.

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootedDaemonGivesARestartedClaimThePlaceOfItsWaitingLaunch(t *testing.T) {
	t.Parallel()
	r := newPacingLive(t, time.Now())
	below := liveDispatchPriority{own: new(2), resolved: new(2)}
	launch := func(n int, name string, first bool) *pacingWake {
		return r.pacedWake(n, name, below, first, supervise.WakeLaunch, r.unfinished)
	}
	var older []*pacingWake
	for i := 101; i <= 103; i++ {
		older = append(older, launch(i, fmt.Sprintf("older First launch %d", i), true))
	}
	stopped := launch(201, "controller stop/retry", false)
	var second []*pacingWake
	for i := 202; i <= 205; i++ {
		second = append(second, launch(i, fmt.Sprintf("later boot Second launch %d", i), false))
	}
	operatorStopped := launch(206, "operator stopped/retried launch", false)
	operatorWaiting := launch(207, "operator retry of still-waiting launch", false)
	fresh := r.pacedWake(301, "idle claim's pending refresh before fresh-session", below, false, supervise.WakePluginRefresh, r.stale)

	// Idle claims with real work outstanding. Nothing is charged by hand on a queued claim:
	// their actual process deaths below are what charge First relaunches. Displaced ends charge
	// no death and join Second instead.
	live := map[int]supervise.Claim{}
	for _, n := range []int{401, 402, 403, 404, 405, 406, 501, 502} {
		issue := r.key(n)
		c := r.owing(n, r.idle(n, issue, api.DaemonAPIVersion()))
		r.root(n, below, c)
		live[n] = c
	}
	row := r.catchUp(second[len(second)-1].issue)
	burst := r.expect("the sole burst catch-up", r.architectKey(second[len(second)-1].issue), second[len(second)-1].issue,
		pacingBelow, pacingSecond, false, row)
	r.boot()
	// Read the boot burst's line now, but defer new-field judgments until after the overtaking
	// check. Main's catch-up logs lack class/join metadata but still deliver normally.
	burstTurn := r.burstOut(burst)
	r.lineOf(burstTurn)
	bootEstimates := r.checkpoint("the full line before controller actions")
	controller := &p0StartLive{liveProof: r.liveProof}
	controller.registerController()

	// Three old First places leave. T really joins while all three are suspended. On return all
	// three must stand before T. This assertion uses the served order, not new log metadata.
	for _, w := range older {
		r.controllerAction(controller, "/legion/v1/agents/suspend", w)
		r.suspended(w)
	}
	r.checkpoint("three older First places suspended")
	r.clock.advanceTo(r.origin.Add(testWakeInterval / 6))
	target := r.deathWake("target joined while three older places were suspended", live[401], false)
	withoutOlder := r.checkpoint("target alone ahead of the Second backlog")[target.key]
	r.clock.advanceTo(r.origin.Add(2 * testWakeInterval / 6))
	for _, w := range older {
		r.controllerAction(controller, "/legion/v1/agents/resume", w)
		w.waiting, w.kept = true, true
	}
	withOlder := r.checkpoint("all three older First places restored ahead of the target")

	// A is a charged-death First relaunch, raised by the real runtime observation, not by setting
	// DeathCharged on a queued claim (a spawn normalizes that away). H1..H3 join after A.
	charged := r.deathWake("charged-death suspend/resume", live[402], false)
	h1 := r.deathWake("First join after charged relaunch H1", live[403], false)
	h2 := r.deathWake("First join after charged relaunch H2", live[404], false)
	h3 := r.deathWake("First join after charged relaunch H3", live[405], false)

	// Stop/retry on the second of the three route subjects. The later boot wakes are selected
	// from their old served order, not by a fixture-shaped assumption about concurrent refresh
	// joins. A displaced relaunch joins after the old place and before the retry as well.
	var afterStopped, afterFresh, afterOperator []*pacingWake
	for _, w := range append(slices.Clone(second), operatorStopped) {
		if bootEstimates[w.key].After(bootEstimates[stopped.key]) {
			afterStopped = append(afterStopped, w)
		}
		if bootEstimates[w.key].After(bootEstimates[fresh.key]) {
			afterFresh = append(afterFresh, w)
		}
		if bootEstimates[w.key].After(bootEstimates[operatorStopped.key]) {
			afterOperator = append(afterOperator, w)
		}
	}
	if len(afterStopped) == 0 {
		t.Fatal("stop/retry needs later boot wakes of its own class and queue")
	}
	r.controllerAction(controller, "/legion/v1/agents/stop", stopped)
	r.awaitClaimState(stopped.key.claim, supervise.StateRetired)
	stopped.waiting = false
	r.clock.advanceTo(r.origin.Add(3 * testWakeInterval / 6))
	laterSecond := r.deathWake("Second join after both old launch places", live[501], true)
	r.controllerAction(controller, "/legion/v1/agents/retry", stopped)
	stopped.waiting, stopped.kept = true, true

	// Fresh-session must operate on a real idle claim with a live process and a refresh waiting,
	// not on a processless launching claim, which the route correctly refuses CLAIM_UNSETTLED.
	r.clock.advanceTo(r.origin.Add(4 * testWakeInterval / 6))
	r.controllerAction(controller, "/legion/v1/claims/fresh-session", fresh)
	fresh.waiting = false
	freshRestart := r.expect("controller fresh-session replacement launch", pacingKey{claim: fresh.key.claim, kind: supervise.WakeLaunch},
		fresh.issue, pacingBelow, pacingSecond, false, 0)
	freshRestart.joinedAt, freshRestart.joinTurn, freshRestart.kept = fresh.joinedAt, fresh.joinTurn, true
	r.checkpoint("stop/retry and fresh-session returned at their old places")
	// The fresh-session launch holds the refresh's boot place, so it is a later join of each
	// restarted launch whose boot place stood ahead of that one.
	if bootEstimates[fresh.key].After(bootEstimates[stopped.key]) {
		afterStopped = append(afterStopped, freshRestart)
	}
	if bootEstimates[fresh.key].After(bootEstimates[operatorStopped.key]) {
		afterOperator = append(afterOperator, freshRestart)
	}
	afterStopped = append(afterStopped, laterSecond)
	afterFresh = append(afterFresh, laterSecond)
	afterOperator = append(afterOperator, laterSecond)

	// The operator's stop and retry of a phase worker restart its phase (api retryStart,
	// restartWorkedPhase), and the restarted start is a paced spawn, as the controller's is: its
	// launch takes back its old launch's place, ahead of every later join of its class and queue,
	// laterSecond among them, which joined after its old place and before this retry.
	r.operatorAction(operatorStopped, "stop")
	r.awaitClaimState(operatorStopped.key.claim, supervise.StateRetired)
	operatorStopped.waiting = false
	r.checkpoint("after the operator's stop, before its retry")
	r.operatorAction(operatorStopped, "retry")
	operatorStopped.waiting, operatorStopped.kept = true, true
	r.checkpoint("the operator's stop/retry returned at its old place")
	// The operator's retry of a claim whose launch waits runs that launch at once, with no clock
	// movement and no pacing turn (machineRetry, runDroppedLaunchForRetry).
	r.immediateRetry(operatorWaiting)

	// Suspend A past the exact turn its old place would have had. H1 takes that turn while A
	// remains suspended, and H2/H3 still wait. Returning A must retain First after letGo cleared
	// its charged death, and overtake neither H1 (already gone) nor let H2/H3 overtake it.
	r.clock.advanceTo(r.origin.Add(5 * testWakeInterval / 6))
	beforeSuspension := r.checkpoint("before suspending the charged-death relaunch")
	oldTurn := beforeSuspension[charged.key]
	r.controllerAction(controller, "/legion/v1/agents/suspend", charged)
	r.suspended(charged)
	r.checkpoint("charged-death relaunch suspended, its old turn now belongs to a later wake")
	for r.clock.Now().Before(oldTurn) {
		r.turnOut()
		if target.out != nil {
			testwait.Eventually(t, "the later target's runtime launch, before judging overtaking", func() bool {
				return r.rt.launchesOf(target.key.claim) == 1
			})
			for _, w := range older {
				if w.out == nil || w.out.index > target.out.index {
					t.Fatalf("later First wake %s actually ran at turn %d before restarted launch %s: the old place was not kept",
						target.name, target.out.index, w.name)
				}
			}
		}
	}
	for _, w := range older {
		if !withOlder[w.key].Before(withOlder[target.key]) {
			t.Fatalf("restored launch estimate does not stand ahead of the later target: %s=%s target=%s",
				w.name, withOlder[w.key], withOlder[target.key])
		}
	}
	if !withOlder[target.key].After(withoutOlder) {
		t.Fatalf("target's refreshed estimate %s leaves out the three older restored places; before return it was %s",
			withOlder[target.key], withoutOlder)
	}
	if charged.out != nil || r.rt.launchesOf(charged.key.claim) != 0 || h1.out == nil || h2.out != nil || h3.out != nil {
		t.Fatalf("suspension did not span the old turn with later First wakes still waiting: A=%+v H1=%+v H2=%+v H3=%+v", charged.out, h1.out, h2.out, h3.out)
	}
	r.awaitClaimState(charged.key.claim, supervise.StateSuspended)
	r.controllerAction(controller, "/legion/v1/agents/resume", charged)
	charged.waiting, charged.kept = true, true
	returned := r.checkpoint("charged-death relaunch returned in First at its original position")
	if !returned[charged.key].Before(returned[h2.key]) || !returned[charged.key].Before(returned[h3.key]) {
		t.Fatalf("later First wakes overtake charged relaunch after resume: A=%s H2=%s H3=%s", returned[charged.key], returned[h2.key], returned[h3.key])
	}
	laterFirst := r.deathWake("First join after the charged relaunch returned", live[406], false)
	lastSecond := r.deathWake("Second join after both controller replacements returned", live[502], true)
	afterStopped = append(afterStopped, lastSecond)
	afterFresh = append(afterFresh, lastSecond)
	afterOperator = append(afterOperator, lastSecond)
	r.checkpoint("all later wakes joined, exact estimates refreshed")
	for len(r.waitingKeys()) > 0 {
		r.turnOut()
	}
	for _, w := range older {
		r.before(w, target)
	}
	r.before(charged, h2, h3, laterFirst)
	r.before(stopped, afterStopped...)
	r.before(operatorStopped, afterOperator...)
	r.before(freshRestart, afterFresh...)
	// Only after proving actual order do new metadata assertions run. This preserves the
	// frozen-main control's behavioural failure even if old releases log no joinedAt/keptPlace.
	for _, turn := range r.turns {
		r.judge(turn)
	}
	for _, w := range append(slices.Clone(older), charged, stopped, operatorStopped, freshRestart) {
		if w.out == nil || w.out.line["keptPlace"] != true ||
			!pacingTime(t, w.name, w.out.line, "joinedAt").Equal(w.joinedAt) {
			t.Fatalf("restarted launch did not log its kept original join: %s: %+v", w.name, w.out)
		}
	}
}

func (r *pacingLive) controllerAction(controller *p0StartLive, path string, w *pacingWake) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, path, api.ClaimRequest{
		GrantID: controller.controllerGrant(), Issue: w.issue, Role: string(claim.RoleImplementer),
	}, false)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the controller's %s of %s = %d %s, want 200 or 202", path, w.name, status, body)
	}
}

func (r *pacingLive) awaitClaimState(token claim.Token, state supervise.ClaimState) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the served claim %s to be %s", token, state), func() bool {
		return r.d.claim(token).State == string(state)
	})
}

func (r *pacingLive) suspended(w *pacingWake) {
	r.t.Helper()
	r.awaitClaimState(w.key.claim, supervise.StateSuspended)
	if c := r.d.claim(w.key.claim); c.SuspendedBy != string(supervise.SuspendedByController) {
		r.t.Fatalf("the controller's suspension is not recorded as its own: %+v", c)
	}
	w.waiting = false
}

func (r *pacingLive) operatorAction(w *pacingWake, action string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(w.key.claim)+"/"+action, nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's %s of %s = %d %s, want 200 or 202", action, w.name, status, body)
	}
}

func (r *pacingLive) immediateRetry(w *pacingWake) {
	r.t.Helper()
	now := r.clock.Now()
	before := r.rt.launchesOf(w.key.claim)
	r.operatorAction(w, "retry")
	// A drain fence waits for the API's posted start without moving the pacing clock. A mutant
	// that parks it instead finishes that decision too, so it fails the following state/order
	// assertion rather than waiting for a pacing timer forever.
	fence := make(chan struct{})
	r.supervisor().drained(w.key.claim, fence)
	testwait.Receive(r.t, "the operator retry decision's inbox fence", fence)
	if _, waits := r.waitingNow()[w.key]; waits {
		r.t.Fatalf("the operator's retry of %s still waits for a paced turn; clock stayed at %s", w.name, now)
	}
	testwait.Eventually(r.t, "the operator retry's immediate runtime launch of "+w.name, func() bool {
		return r.rt.launchesOf(w.key.claim) == before+1
	})
	w.waiting = false
	testwait.Until(r.t, "the operator retry's unpaced wake line", func() (map[string]any, bool) {
		lines := r.linesOf(w.key, false)
		if len(lines) == 0 {
			return nil, false
		}
		return lines[len(lines)-1], true
	})
	// Removal changes later estimates, but the retry itself consumes no turn or token. Re-read
	// the new order, and letOut will check every remaining estimate against its actual turn.
	r.checkpoint("after the operator's immediate retry of " + w.name)
}
