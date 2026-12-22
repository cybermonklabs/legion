package daemon

// Controller actions use the daemon's routes under a registered controller's grant,
// and process deaths enter through the runtime's observation stream. Actual ordering
// is checked before bounds or log fields, so a lost place fails at an overtaking wake.

import (
	"context"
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

// A claim the controller stops while its launch waits keeps that launch's place, also once its
// machine has left the supervisor. Its issue is done when the stop lands, so the stop's own write
// leaves the claim over (queued, its issue out of the workflow for good: supervise.ClaimOver) and
// the supervisor lets its machine go; a machine built again from its row, twice, leaves the same
// way. Once the issue is back in the workflow, the claim's retry puts the launch back ahead of the
// later one from the place the row kept, and the launch, once it goes, clears the saved place.
func TestAnEvictedStoppedClaimKeepsItsWaitingLaunchPlace(t *testing.T) {
	t.Parallel()
	r := newPacingLive(t, time.Now())
	priority := liveDispatchPriority{own: new(2), resolved: new(2)}
	first := r.pacedWake(201, "first launch", priority, false, supervise.WakeLaunch, r.unfinished)
	second := r.pacedWake(202, "second launch", priority, false, supervise.WakeLaunch, r.unfinished)
	row := r.catchUp(second.issue)
	burst := r.expect("burst catch-up", r.architectKey(second.issue), second.issue, pacingSecond, row)
	r.boot()
	r.lineOf(r.burstOut(burst))
	due := r.checkpoint("both launches waiting")
	stopped, later := first, second
	if due[second.key].Before(due[first.key]) {
		stopped, later = second, first
	}
	controller := &p0StartLive{liveProof: r.liveProof}
	controller.registerController()
	r.setIssueStatus(stopped.issue, "done")
	r.controllerAction(controller, "/legion/v1/agents/stop", stopped)
	r.awaitClaimState(stopped.key.claim, supervise.StateQueued)
	stopped.waiting = false
	r.wantOver(stopped.key.claim)
	r.awaitEvicted(stopped.key.claim, "the stopped claim's machine to leave the supervisor")
	for range 2 {
		_, release, found, err := r.supervisor().MachineOf(context.Background(), stopped.key.claim)
		if err != nil || !found {
			t.Fatalf("reload stopped claim: found=%t err=%v", found, err)
		}
		release()
		r.awaitEvicted(stopped.key.claim, "the reloaded stopped machine to leave the supervisor")
	}
	r.setIssueStatus(stopped.issue, "in_progress")
	r.checkpoint("stopped launch absent")
	r.controllerAction(controller, "/legion/v1/agents/retry", stopped)
	stopped.waiting, stopped.kept = true, true
	due = r.checkpoint("stopped launch returned")
	if !due[stopped.key].Before(due[later.key]) {
		t.Fatalf("restarted launch's estimate %s is not before later launch's %s", due[stopped.key], due[later.key])
	}
	r.turnOut()
	r.turnOut()
	r.before(stopped, later)
	testwait.Eventually(t, "the launched claim to clear its saved position", func() bool {
		c, found, err := r.st.ClaimOfProject(context.Background(), r.project, stopped.key.claim)
		if err != nil {
			t.Fatalf("read launched claim: %v", err)
		}
		return found && c.WakePlace == nil
	})
}

// A claim the controller stops while its launch waits keeps that launch's place across a restart
// of the daemon. Its issue is done when the stop lands, so the claim is over and its machine leaves
// the supervisor before the daemon stops; the issue is back in the workflow before the next boot,
// which builds the claim's machine from its row with the place the row kept.
func TestAStoppedClaimKeepsItsWaitingLaunchPlaceAcrossDaemonRestart(t *testing.T) {
	t.Parallel()
	r := newPacingLive(t, time.Now())
	priority := liveDispatchPriority{own: new(2), resolved: new(2)}
	first := r.pacedWake(201, "first launch", priority, false, supervise.WakeLaunch, r.unfinished)
	second := r.pacedWake(202, "second launch", priority, false, supervise.WakeLaunch, r.unfinished)
	row := r.catchUp(second.issue)
	burst := r.expect("first boot catch-up", r.architectKey(second.issue), second.issue, pacingSecond, row)
	r.boot()
	r.lineOf(r.burstOut(burst))
	due := r.checkpoint("both launches waiting")
	stopped, later := first, second
	if due[second.key].Before(due[first.key]) {
		stopped, later = second, first
	}
	controller := &p0StartLive{liveProof: r.liveProof}
	controller.registerController()
	r.setIssueStatus(stopped.issue, "done")
	r.controllerAction(controller, "/legion/v1/agents/stop", stopped)
	r.awaitClaimState(stopped.key.claim, supervise.StateQueued)
	stopped.waiting = false
	r.wantOver(stopped.key.claim)
	r.awaitEvicted(stopped.key.claim, "the stopped claim's machine to leave the supervisor")
	r.d.stop()
	r.setIssueStatus(stopped.issue, "in_progress")
	rebindHeldPorts(t, &r.cfg)
	issue := r.root(203, priority)
	row = r.catchUp(issue)
	restartBurst := r.expect("second boot catch-up", r.architectKey(issue), issue, pacingSecond, row)
	r.mu.Lock()
	r.sup = nil
	r.mu.Unlock()
	r.boot()
	r.lineOf(r.burstOut(restartBurst))
	// The stop left the claim queued with its session kept and stored nothing else, so the
	// restarted daemon's boot starts it again as the queued owner of its issue's phase (workflow's
	// booted), and its launch comes back at the place the stop kept for it.
	stopped.waiting, stopped.kept = true, true
	due = r.checkpoint("stopped launch back at its place after daemon restart")
	if !due[stopped.key].Before(due[later.key]) {
		t.Fatalf("restarted launch's estimate %s is not before later launch's %s", due[stopped.key], due[later.key])
	}
	r.turnOut()
	r.turnOut()
	r.before(stopped, later)
}

func TestABootedDaemonGivesARestartedClaimThePlaceOfItsWaitingLaunch(t *testing.T) {
	t.Parallel()
	r := newPacingLive(t, time.Now())
	ordinary := liveDispatchPriority{own: new(2), resolved: new(2)}
	own := liveDispatchPriority{own: new(0), resolved: new(0)}
	inherited := liveDispatchPriority{resolved: new(0), from: "LEGION-900"}
	r.board.place(inherited.from, "in_progress", "", false)
	r.board.prioritize(inherited.from, own)
	levels := []liveDispatchPriority{ordinary, own, inherited}
	launch := func(n int, name string, priority liveDispatchPriority, first bool) *pacingWake {
		return r.pacedWake(n, name, priority, first, supervise.WakeLaunch, r.unfinished)
	}
	var older []*pacingWake
	for i := 101; i <= 103; i++ {
		older = append(older, launch(i, fmt.Sprintf("older First launch %d", i), levels[i-101], true))
	}
	stopped := launch(201, "controller stop/retry", ordinary, false)
	var second []*pacingWake
	for i := 202; i <= 219; i++ {
		if i == 206 || i == 207 {
			continue
		}
		second = append(second, launch(i, fmt.Sprintf("later boot Second launch %d", i), levels[(i-201)%len(levels)], false))
	}
	operatorStopped := launch(206, "operator stopped/retried launch", ordinary, false)
	operatorWaiting := launch(207, "operator retry of still-waiting launch", own, false)
	marked := launch(220, "Second launch marked after a turn", inherited, false)
	// The plugin refreshes are turn-end relaunches: each claim is stale and in a turn that began
	// before the boot, so the boot's pass holds its relaunch for that turn's end, and the refresh
	// joins Second when the test ends the turn (laterPluginRefresh). An idle stale claim would
	// join nothing: only its next task relaunches it.
	var refreshes []*pacingWake
	var refreshTurns []*staleTurn
	for i := 301; i <= 303; i++ {
		refreshTurns = append(refreshTurns, r.staleInATurn(i, levels[i-301], fmt.Sprintf("Second plugin refresh %d", i)))
	}
	markedTurn := r.staleInATurn(304, own, "plugin refresh moved to First after the charged launch")

	// This claim's turn stays held past the boot: it takes no refresh place until the test ends
	// it, after the controller's actions.
	heldTurn := r.staleInATurn(305, ordinary, "plugin refresh raised by the held turn's end")

	// Only actual process deaths charge a relaunch. Displaced processes instead join Second.
	live := map[int]supervise.Claim{}
	for i, n := range []int{401, 402, 403, 404, 405, 406, 501, 502} {
		issue := r.key(n)
		c := r.owing(n, r.idle(n, issue, api.DaemonAPIVersion()))
		r.root(n, levels[i%len(levels)], c)
		live[n] = c
	}
	catchChild := r.catchUpFamily(601, 602, ordinary)
	row := r.catchUp(second[len(second)-1].issue)
	burst := r.expect("the sole burst catch-up", r.architectKey(second[len(second)-1].issue),
		second[len(second)-1].issue, pacingSecond, row)
	r.boot()
	address := waveStreamAddress(t, r.logs)
	for _, held := range append(append(slices.Clone(refreshTurns), markedTurn), heldTurn) {
		held.dial(t, r, address)
	}
	burstTurn := r.burstOut(burst)
	r.lineOf(burstTurn)
	for _, held := range refreshTurns {
		refreshes = append(refreshes, r.laterPluginRefresh(held))
	}
	markedRefresh := r.laterPluginRefresh(markedTurn)
	bootEstimates := r.checkpoint("the full line before controller actions")
	controller := &p0StartLive{liveProof: r.liveProof}
	controller.registerController()
	// Use the served order to choose the refresh whose old place fresh-session must retain.
	// At least two other Second refreshes then remain to test ordering against later refreshes.
	fresh := refreshes[0]
	for _, w := range refreshes[1:] {
		if bootEstimates[w.key].Before(bootEstimates[fresh.key]) {
			fresh = w
		}
	}
	state := r.d.state()
	if got := state.Issues[older[2].issue]; priorityText(got.Priority) != "none" ||
		priorityText(got.ResolvedPriority) != "P0" || got.PriorityFrom != inherited.from {
		t.Fatalf("the board's inherited P0 is not served as inherited: %+v", got)
	}
	if priorityText(state.Issues[older[0].issue].ResolvedPriority) != "P2" ||
		priorityText(state.Issues[older[1].issue].Priority) != "P0" {
		t.Fatal("the same First queue must contain P2 followed by own and inherited P0 launches")
	}

	// The target joins while three older First places are absent. Their return must put all
	// three back ahead of it and move its estimate by the turns they restored.
	for _, w := range older {
		r.stoppedByController(controller, w)
	}
	r.checkpoint("three older First places stopped")
	r.clock.advanceTo(r.origin.Add(testWakeInterval / 6))
	target := r.deathWake("target joined while three older places were stopped", live[401], false)
	withoutOlder := r.checkpoint("target alone ahead of the Second backlog")[target.key]
	r.clock.advanceTo(r.origin.Add(2 * testWakeInterval / 6))
	for _, w := range older {
		r.controllerAction(controller, "/legion/v1/agents/retry", w)
		w.waiting, w.kept, w.entry = true, true, r.turn
	}
	withOlder := r.checkpoint("all three older First places restored ahead of the target")
	charged := r.deathWake("charged-death stop/retry", live[402], false)
	h1 := r.deathWake("First join after charged relaunch H1", live[403], false)
	h2 := r.deathWake("First join after charged relaunch H2", live[404], false)
	h3 := r.deathWake("First join after charged relaunch H3", live[405], false)

	// A running child's todo opens its next run. Its architect's real start raises a new held
	// catch-up after the boot, unlike seeded held rows, which boot restores before any launch.
	laterCatch := r.laterCatchUp(catchChild, r.key(601))
	laterRefresh := r.laterPluginRefresh(heldTurn)
	var afterStopped, afterFresh, afterOperator []*pacingWake
	for _, w := range append(append(slices.Clone(second), operatorStopped), refreshes...) {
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
	// The refresh itself will be replaced by freshRestart, not let out under its old kind.
	afterStopped = slices.DeleteFunc(afterStopped, func(w *pacingWake) bool { return w == fresh })
	afterOperator = slices.DeleteFunc(afterOperator, func(w *pacingWake) bool { return w == fresh })
	r.controllerAction(controller, "/legion/v1/agents/stop", stopped)
	r.awaitClaimState(stopped.key.claim, supervise.StateQueued)
	stopped.waiting = false
	r.clock.advanceTo(r.origin.Add(3 * testWakeInterval / 6))
	laterSecond := r.deathWake("Second join after both old launch places", live[501], true)
	r.controllerAction(controller, "/legion/v1/agents/retry", stopped)
	stopped.waiting, stopped.kept = true, true

	// Fresh-session needs an idle process whose refresh waits, not a processless launch.
	r.clock.advanceTo(r.origin.Add(4 * testWakeInterval / 6))
	r.controllerAction(controller, "/legion/v1/claims/fresh-session", fresh)
	fresh.waiting = false
	freshRestart := r.expect("controller fresh-session replacement launch",
		pacingKey{claim: fresh.key.claim, kind: supervise.WakeLaunch}, fresh.issue, pacingSecond, 0)
	freshRestart.joinedAt, freshRestart.joinTurn, freshRestart.kept = fresh.joinedAt, fresh.joinTurn, true
	r.checkpoint("stop/retry and fresh-session returned at their old places")
	if bootEstimates[fresh.key].After(bootEstimates[stopped.key]) {
		afterStopped = append(afterStopped, freshRestart)
	}
	if bootEstimates[fresh.key].After(bootEstimates[operatorStopped.key]) {
		afterOperator = append(afterOperator, freshRestart)
	}
	afterStopped = append(afterStopped, laterSecond, laterCatch, laterRefresh)
	afterFresh = append(afterFresh, laterSecond, laterCatch, laterRefresh)
	afterOperator = append(afterOperator, laterSecond, laterCatch, laterRefresh)

	// The operator restarts a stopped phase worker at its old place. Retrying a launch that
	// still waits instead runs it immediately, without moving the clock or consuming a turn.
	r.operatorAction(operatorStopped, "stop")
	r.awaitClaimState(operatorStopped.key.claim, supervise.StateQueued)
	operatorStopped.waiting = false
	r.checkpoint("after the operator's stop, before its retry")
	r.operatorAction(operatorStopped, "retry")
	operatorStopped.waiting, operatorStopped.kept = true, true
	r.checkpoint("the operator's stop/retry returned at its old place")
	r.immediateRetry(operatorWaiting)

	// Leave the charged relaunch absent past its old exact turn. H1 takes that turn, while
	// H2/H3 still wait. Marks after the first turn append behind those existing First wakes.
	r.clock.advanceTo(r.origin.Add(5 * testWakeInterval / 6))
	oldTurn := r.checkpoint("before stopping the charged-death relaunch")[charged.key]
	r.stoppedByController(controller, charged)
	r.checkpoint("charged-death relaunch stopped, its old turn now belongs to a later wake")
	for r.clock.Now().Before(oldTurn) {
		r.turnOut()
		if r.turn == 1 {
			if !marked.waiting || !markedRefresh.waiting || !r.clock.Now().After(r.origin) {
				t.Fatal("both message marks require a waiting Second wake after a turn and clock move")
			}
			r.message(markedRefresh)
			r.message(marked)
		}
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
	r.clock.advanceTo(oldTurn.Add(testWakeInterval / 6))
	for _, w := range older {
		if !withOlder[w.key].Before(withOlder[target.key]) {
			t.Fatalf("restored launch estimate does not stand ahead of the later target: %s=%s target=%s",
				w.name, withOlder[w.key], withOlder[target.key])
		}
	}
	if !withOlder[target.key].After(withoutOlder) {
		t.Fatalf("target's estimate %s leaves out three restored places; before return it was %s", withOlder[target.key], withoutOlder)
	}
	if charged.out != nil || r.rt.launchesOf(charged.key.claim) != 0 || h1.out == nil || h2.out != nil || h3.out != nil {
		t.Fatalf("the stop did not pass the old turn with later First wakes still waiting: A=%+v H1=%+v H2=%+v H3=%+v",
			charged.out, h1.out, h2.out, h3.out)
	}
	r.awaitClaimState(charged.key.claim, supervise.StateQueued)
	r.controllerAction(controller, "/legion/v1/agents/retry", charged)
	charged.waiting, charged.kept, charged.entry = true, true, r.turn
	returned := r.checkpoint("charged-death relaunch returned in First at its original position")
	if !returned[charged.key].Before(returned[h2.key]) || !returned[charged.key].Before(returned[h3.key]) {
		t.Fatalf("later First wakes overtake charged relaunch after its retry: A=%s H2=%s H3=%s",
			returned[charged.key], returned[h2.key], returned[h3.key])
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
		r.before(w, target, charged, h1, h2, h3, markedRefresh, marked, laterFirst)
		for _, other := range older {
			if bootEstimates[other.key].After(bootEstimates[w.key]) {
				r.before(w, other)
			}
		}
	}
	r.before(charged, h2, h3, markedRefresh, marked, laterFirst)
	r.before(stopped, afterStopped...)
	r.before(operatorStopped, afterOperator...)
	r.before(freshRestart, afterFresh...)
	for i, later := range [][]*pacingWake{afterStopped, afterFresh, afterOperator} {
		for _, kind := range []supervise.WakeKind{supervise.WakePluginRefresh, supervise.WakeCatchUp} {
			if !slices.ContainsFunc(later, func(w *pacingWake) bool { return w.key.kind == kind && w.out != nil }) {
				t.Fatalf("restored Second launch %d has no later let-out of kind %s", i, kind)
			}
		}
	}
	if markedRefresh.out == nil || markedRefresh.out.queue != pacingFirst {
		t.Fatal("restored First launches have no later First plugin refresh")
	}
	for _, w := range []*pacingWake{target, charged, marked} {
		r.pacingBound(w)
	}
	shares := map[string]int{}
	for _, turn := range r.turns {
		if turn.first > 0 {
			if turn.second == 0 {
				t.Fatalf("Second backlog emptied while First still waited at turn %d", turn.index)
			}
			shares[turn.queue]++
		}
		r.judge(turn)
	}
	if shares[pacingFirst] < 3 || shares[pacingSecond] == 0 {
		t.Fatalf("the full line exercised no three-in-four queue share: %v", shares)
	}
	if marked.entry < 1 || marked.joinTurn != 0 || !marked.joinedAt.Equal(r.origin) ||
		marked.out.line["turnsWaited"] != float64(marked.out.index) {
		t.Fatalf("the message mark reset the launch's original join diagnostics: %+v", marked)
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

// awaitClaimState waits for the operator's view to serve token's claim in state. Its callers wait
// for queued and working, which the view's word and turn name alone, so it reads no store.
func (r *pacingLive) awaitClaimState(token claim.Token, state supervise.ClaimState) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the served claim %s to be %s", token, state), func() bool {
		return claimHeldIn(r.d.claim(token), state, nil)
	})
}

// setIssueStatus writes issue's status in SQL alone, which moves the over mark of its queued claims
// (the store's issues_status_changes_move_claims_over) and tells the daemon nothing: a claim written
// queued after the issue left the workflow for good is over by its own write, and one the daemon
// next reads is read as the store holds it.
func (r *pacingLive) setIssueStatus(issue, status string) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `update issues set status = $2 where key = $1`, issue, status); err != nil {
		r.t.Fatalf("set the status of %s to %s: %v", issue, status, err)
	}
}

// wantOver fails unless the store holds token's claim over (supervise.ClaimOver).
func (r *pacingLive) wantOver(token claim.Token) {
	r.t.Helper()
	c, found, err := r.st.ClaimOfProject(context.Background(), r.project, token)
	if err != nil || !found || !supervise.ClaimOver(&c) {
		r.t.Fatalf("the stored claim %s is %s with over %t (found %t, %v), want it queued and over", token, c.State, c.Over, found, err)
	}
}

// awaitEvicted waits for the booted daemon's supervisor to hold no machine of token's claim.
func (r *pacingLive) awaitEvicted(token claim.Token, what string) {
	r.t.Helper()
	testwait.Eventually(r.t, what, func() bool {
		_, found := r.supervisor().supervisedMember(token)
		return !found
	})
}

// stoppedByController is the controller's stop of w's claim, which ends its session, leaving it
// queued, and takes its wake out of the line until its retry.
func (r *pacingLive) stoppedByController(controller *p0StartLive, w *pacingWake) {
	r.t.Helper()
	r.controllerAction(controller, "/legion/v1/agents/stop", w)
	r.awaitClaimState(w.key.claim, supervise.StateQueued)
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
	turn, pacedLines := r.turn, len(r.linesOf(w.key, true))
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
	if !r.clock.Now().Equal(now) || r.turn != turn || len(r.linesOf(w.key, true)) != pacedLines {
		r.t.Fatalf("the operator's immediate retry moved the clock or took a paced turn for %s", w.name)
	}
	// Removal changes later estimates, but the retry itself consumes no turn or token. Re-read
	// the new order, and letOut will check every remaining estimate against its actual turn.
	r.checkpoint("after the operator's immediate retry of " + w.name)
}
