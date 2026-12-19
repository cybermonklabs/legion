package supervise

// The replacement hold: an automatic refresh of a stale plugin replaces no process whose own
// report names background work still running, or that has not reported since its last turn
// began, or whose report the store cannot read (ReplacementHold). The machine reads the rule at
// every point that decides such a replacement: the lane's decision for the boot pass, the sweep,
// the turn-end retry and the activity trigger (refreshPlugin), a stale re-registration
// (staleRegistration), and the turn of every parked wake that starts the replacement (runWake).
// A hold parks no wake, takes no credit of the refresh gate, charges nothing and keeps the
// process, its task and the mark of the last relaunch; the claim stays stale, which is the refresh
// still owed, and one line names the hold and what the machine read (holdsReplacement). The hold
// for a turn keeps the line it has always had (holdStaleRelaunch). The project controller keeps
// its immediate relaunch; a launch over a claim that records no process reads no hold, since it
// lets no process go; and neither does the wake an initial registration raises, since no report
// can exist at that process's launch. The row of each automatic replacement path is
// plugin_hold_paths_test.go's (TestEveryAutomaticReplacementPathReadsTheHold), over the rig this
// file builds.

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// workHoldLine is the one line a replacement the rule holds writes, for a hold other than a turn's
// (holdsReplacement).
const workHoldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported"

// turnHoldLine is the line of a replacement held for the agent's turn (holdStaleRelaunch).
const turnHoldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"

// overturnedLine is the line of a refresh wake whose turn finds the claim current or in a turn
// (staleReplacementOverturned).
const overturnedLine = "supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass"

// errActivityRead is the store's failure to read a launch's activity report
// (fail("ClaimActivity")).
var errActivityRead = errors.New("the claim store did not answer the activity read")

// The rule itself, over each reading of the claim and its report, in the order it reads them: a
// claim that records no process is never held, since no launch over it lets a process go; the
// project controller is never held; a claim in a turn is held for that turn; a read the store
// failed is held; no report, which is how the store answers a launch that has reported nothing and
// a report of another launch, and a report with no time are held as unreported; and a report is
// read against the claim's last turn's start (claim.ReadSessionWork): one read before it is
// unreported, and one read at or after it holds for background work it names running and lets the
// replacement through where it names none.
func TestReplacementHoldOfEachReading(t *testing.T) {
	t.Parallel()
	lastTurn := epoch.Add(time.Hour)
	// Each claim records the process the fixture's live states record (fixture).
	worker := fixture(StateIdle)
	worker.LastTurnStart = lastTurn
	working := fixture(StateWorking)
	working.LastTurnStart = lastTurn
	ready := fixture(StateReady)
	noProcess := worker
	noProcess.Locator = nil
	controller := controllerClaim()
	controller.State, controller.LastTurnStart, controller.Locator = StateIdle, lastTurn, worker.Locator
	controllerWorking := controller
	controllerWorking.State = StateWorking
	settled := func(at time.Time) ActivityReport { return ActivityReport{At: at} }
	running := func(at time.Time) ActivityReport {
		return ActivityReport{At: at, Background: true, Kinds: []string{"async-job"}}
	}

	for _, row := range []struct {
		name    string
		claim   Claim
		report  ActivityReport
		readErr error
		want    RefreshHold
	}{
		// No report: the store answers a report of another launch as this too, the zero report,
		// whatever the row holds (store.Store.ClaimActivity), which internal/store's
		// TestARelaunchRecordsItsEndedWorkOnTheClaimRow holds in its subtest "the read answers the
		// report of the launch it names and of no other"; so the rule reads such a report as it
		// reads none.
		{name: "none", claim: worker, want: HoldUnreported},
		// A report with no time is no report, whatever else it names.
		{name: "null-at", claim: worker, report: ActivityReport{Background: true, Kinds: []string{"async-job"}}, want: HoldUnreported},
		{name: "before-last-turn", claim: worker, report: settled(lastTurn.Add(-time.Nanosecond)), want: HoldUnreported},
		{name: "running-before-last-turn", claim: worker, report: running(lastTurn.Add(-time.Nanosecond)), want: HoldUnreported},
		{name: "at-last-turn", claim: worker, report: settled(lastTurn), want: HoldNone},
		{name: "after-last-turn", claim: worker, report: settled(lastTurn.Add(time.Nanosecond)), want: HoldNone},
		{name: "running", claim: worker, report: running(lastTurn), want: HoldBackground},
		{name: "settled", claim: worker, report: settled(lastTurn.Add(time.Second)), want: HoldNone},
		{name: "ready-with-no-turn", claim: ready, report: settled(epoch), want: HoldNone},
		{name: "read-failed", claim: worker, report: settled(lastTurn.Add(time.Second)), readErr: errActivityRead, want: HoldReadFailed},
		{name: "turn", claim: working, report: running(lastTurn), readErr: errActivityRead, want: HoldTurn},
		{name: "no-process", claim: noProcess, report: running(lastTurn), readErr: errActivityRead, want: HoldNone},
		{name: "controller-idle", claim: controller, readErr: errActivityRead, want: HoldNone},
		{name: "controller-turn", claim: controllerWorking, report: running(lastTurn), readErr: errActivityRead, want: HoldNone},
		{name: "controller-running", claim: controller, report: running(lastTurn), want: HoldNone},
		{name: "controller-unreported", claim: controller, want: HoldNone},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ReplacementHold(row.claim, row.report, row.readErr); got != row.want {
				t.Errorf("ReplacementHold(%s claim, %+v, error %v) = %q, want %q",
					row.claim.State, row.report, row.readErr, got, row.want)
			}
		})
	}
}

// refreshHoldRig is one worker claim of a paced daemon whose refresh gate it can read (gatedHarness),
// walked to a state on the harness's contract, which the daemon then moves past: the claim's
// plugin is stale, and the daemon can relaunch onto its own (PluginRelaunchable). The walk spends
// the limiter's burst, so a relaunch the rule lets through parks a wake rather than running where
// it is raised.
type refreshHoldRig struct {
	*harness
	gate *fakeAdmitter
	// What mark read before the act under test, which a hold leaves as it was.
	kept        runtime.Locator
	started     int
	prompted    int
	budgets     Budgets
	relaunchFor int
	// turnLines is how many lines of a relaunch held for a turn were written before the act.
	turnLines int
	// task is the id of the task queueTask handed the claim, "" for none.
	task string
}

func newRefreshHoldRig(t *testing.T, state ClaimState) *refreshHoldRig {
	t.Helper()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(state)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	return &refreshHoldRig{harness: h, gate: gate}
}

// queueTask hands the stale claim a task of its issue's own, which the daemon holds back from a
// process whose every `legion` call it refuses (sendPending's staleRefusesClaim): the task a hold
// must keep, unsent, for the process that replaces this one.
func (r *refreshHoldRig) queueTask() {
	r.t.Helper()
	r.must(RequestDeliver{Claim: r.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	p := r.pending()
	if !p.DeliveredAt.IsZero() {
		r.t.Fatalf("the task handed to the stale claim is %+v, want it held back unsent", p)
	}
	r.task = p.ID
}

// mark reads what a hold must leave as it was: the process, the starts, the prompts, the budgets
// and the mark of the last relaunch, and the lines of a turn's hold written so far.
func (r *refreshHoldRig) mark() {
	r.t.Helper()
	c := r.claim()
	r.kept, r.started, r.prompted = r.locator(), r.starts(r.token), len(r.prompts())
	r.budgets, r.relaunchFor = c.Budgets, c.PluginRelaunchFor
	r.turnLines = len(r.records.of(turnHoldLine))
}

// pass is the daemon's stale-plugin pass over the claim with a credit of the gate, as
// refreshStalePlugins posts a claim it reads idle (refreshPass).
func (r *refreshHoldRig) pass(trigger string) {
	r.t.Helper()
	r.mustRefreshPass(r.gate, trigger)
}

// reregister is the recorded session registering again on the contract the process speaks.
func (r *refreshHoldRig) reregister() error {
	return r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})
}

// reportsThroughTheMachine is the process's report that nothing of its own runs, as internal/api
// sends the report of a claim whose plugin is stale: as a request of the machine, which writes it
// to the store (RequestActivity, Deps.PutClaimActivity).
func (r *refreshHoldRig) reportsThroughTheMachine() error {
	return r.handle(RequestActivity{Claim: r.token, Generation: r.generation(), Session: session,
		Activity: claim.SessionActivity{At: r.clock.Now()}})
}

// wantStoredReport is the report the store holds for the claim's launch: want's time, whether it
// names running work, and its kinds.
func (h *harness) wantStoredReport(want ActivityReport) {
	h.t.Helper()
	report, held, err := h.store.ClaimActivity(h.ctx, h.token, h.generation())
	if err != nil || !held || !report.At.Equal(want.At) || report.Background != want.Background || !slices.Equal(report.Kinds, want.Kinds) {
		h.t.Errorf("the store holds the report %+v (held %v, error %v) of launch %d, want %+v",
			report, held, err, h.generation(), want)
	}
}

// ownTurn is a turn of the agent's own, a second after the clock stood, which no task of the
// daemon's starts: the claim's last turn then starts after every report it has sent.
func (r *refreshHoldRig) ownTurn() {
	r.t.Helper()
	r.advance(time.Second)
	r.must(StreamTurnStart{Claim: r.token})
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	r.wantState(StateIdle)
}

// wantNothingReplaced is the process kept with nothing started over it, no wake left waiting, no
// credit of the gate left out, nothing charged, the mark of the last relaunch as it was, no
// prompt sent, and the task queueTask handed the claim still held back unsent.
func (r *refreshHoldRig) wantNothingReplaced() {
	r.t.Helper()
	r.wantStarts(r.token, r.started)
	c := r.claim()
	if c.Locator == nil || *c.Locator != r.kept {
		r.t.Errorf("the claim records the process %+v, want the one it ran, %+v", c.Locator, r.kept)
	}
	if c.PluginContract == r.m.deps.PluginContract {
		r.t.Errorf("the claim records contract %d, this daemon's: want it still stale, which is the refresh it is owed", c.PluginContract)
	}
	if held := r.m.View().WakeWaiting; held != nil || readWake(r.m).held {
		r.t.Errorf("the claim holds the wake %+v, want none", held)
	}
	if asks := r.gate.counted(); asks.granted != asks.released {
		r.t.Errorf("the gate granted %d credits and had %d back, want every credit back", asks.granted, asks.released)
	}
	r.m.mu.Lock()
	credit := r.m.refreshCredit
	r.m.mu.Unlock()
	if credit != nil {
		r.t.Error("the machine holds a refresh credit, want none: no launch of the lane is owed")
	}
	if c.Budgets != r.budgets || c.PluginRelaunchFor != r.relaunchFor {
		r.t.Errorf("the claim has budgets %+v and is marked for %d, want %+v and %d: a hold charges and marks nothing",
			c.Budgets, c.PluginRelaunchFor, r.budgets, r.relaunchFor)
	}
	if sent := len(r.prompts()); sent != r.prompted {
		r.t.Errorf("the process was sent %d prompts, want the %d of before", sent, r.prompted)
	}
	if r.task != "" {
		if p := c.Pending; p == nil || p.ID != r.task || !p.DeliveredAt.IsZero() || p.Interrupted {
			r.t.Errorf("the claim holds the task %+v, want %s still held back unsent", p, r.task)
		}
	}
}

// wantHeld is a replacement the rule held as hold: nothing replaced (wantNothingReplaced) and one
// line at Info naming the hold, the claim's launch, the report the machine read (seen: its time
// and its kinds), the claim's last turn's start, the trigger and, for a read that failed, the
// error.
func (r *refreshHoldRig) wantHeld(hold RefreshHold, trigger string, seen ActivityReport, readErr error) {
	r.t.Helper()
	r.wantNothingReplaced()
	if lines := r.records.of(turnHoldLine); len(lines) != r.turnLines {
		r.t.Errorf("logged %d lines that the relaunch waits for the turn, want the %d of before the act: the claim is in no turn",
			len(lines), r.turnLines)
	}
	lines := r.records.of(workHoldLine)
	if len(lines) != 1 {
		r.t.Fatalf("logged %d lines %q, want one", len(lines), workHoldLine)
	}
	line := lines[0]
	if line.level != slog.LevelInfo {
		r.t.Errorf("the hold line is at %s, want INFO", line.level)
	}
	c := r.claim()
	r.wantAttr(line, "hold", string(hold))
	r.wantAttr(line, "generation", fmt.Sprint(c.Generation))
	r.wantAttr(line, "reportedAt", fmt.Sprint(seen.At))
	r.wantAttr(line, "lastTurnStart", fmt.Sprint(c.LastTurnStart))
	r.wantAttr(line, "kinds", fmt.Sprint(seen.Kinds))
	r.wantAttr(line, "trigger", trigger)
	if readErr == nil {
		if got, ok := line.attr("error"); ok {
			r.t.Errorf("the hold line names the error %v, want none: the read was answered", got)
		}
	} else {
		r.wantAttr(line, "error", readErr.Error())
	}
}

// wantTurnHeld is a replacement held for the claim's turn as it always was (holdStaleRelaunch):
// nothing replaced, the relaunch waiting for the turn's end under trigger, and the turn's own line
// once since mark, with no hold line of another kind.
func (r *refreshHoldRig) wantTurnHeld(trigger string) {
	r.t.Helper()
	r.wantNothingReplaced()
	r.m.mu.Lock()
	held := r.m.staleRelaunch
	r.m.mu.Unlock()
	if held == nil || *held != trigger {
		r.t.Errorf("the relaunch waiting for the turn is %v, want one raised by %q", held, trigger)
	}
	if lines := r.records.of(turnHoldLine); len(lines) != r.turnLines+1 {
		r.t.Errorf("logged %d lines that the relaunch waits for the turn, want one since the act", len(lines)-r.turnLines)
	}
	if lines := r.records.of(workHoldLine); len(lines) != 0 {
		r.t.Errorf("logged %d hold lines, want none: the hold is the turn's", len(lines))
	}
}

// wantRelaunchedAtItsWake is a replacement the rule let through: a wake of kind waits over the
// process, its turn replaces that process with one start, and no hold line was written.
func (r *refreshHoldRig) wantRelaunchedAtItsWake(kind WakeKind) {
	r.t.Helper()
	waiting := r.wantWaitingWake(kind)
	r.advance(waiting.At.Sub(r.clock.Now()))
	r.wantStarts(r.token, r.started+1)
	resumes := r.calls("Resume")
	if len(resumes) == 0 || resumes[len(resumes)-1].Previous == nil || *resumes[len(resumes)-1].Previous != r.kept {
		r.t.Errorf("the relaunch resumed %+v, want the process the claim ran, %+v, replaced", resumes, r.kept)
	}
	if lines := r.records.of(workHoldLine); len(lines) != 0 {
		r.t.Errorf("logged %d hold lines, want none: the replacement was let through", len(lines))
	}
}

// Every launch that starts a stale-plugin replacement reads the hold at its turn, whatever lets
// that turn come: a relaunch refused at its turn and raised again, the turn a project pause's end
// lets out, and an operator's task over the parked launch, each over a claim whose process
// reports running work by then. A launch over a claim that records no process reads no hold,
// since it lets no process go: the retry of a launch whose write failed after its let-go, and an
// operator's retry of the wake such a retry parked, start their launch with no report written.
func TestEveryLaunchOfAStalePluginReplacementReadsTheHoldFirst(t *testing.T) {
	t.Parallel()
	// A refused relaunch over a held claim. No retry on TimerRelaunch is armed over a claim that
	// still records its process: relaunchRefused hands the refusal back without one there, and
	// every caller of relaunchLater runs after letGo or over a claim with no process. So the
	// refused relaunch is raised again by the next pass, and its wake's turn reads the hold.
	t.Run("retry", func(t *testing.T) {
		r := newRefreshHoldRig(t, StateIdle)
		store := &unansweredCheckLaunchStore{memStore: r.store}
		r.m.deps.Store = store
		r.reportActivity()
		r.pass("sweep")
		waiting := r.wantWaitingWake(WakePluginRefresh)
		store.failing = true
		r.advance(waiting.At.Sub(r.clock.Now()))
		r.wantStarts(r.token, 1)
		if _, armed := r.m.timers[TimerRelaunch]; armed {
			t.Fatal("the refused turn armed a retry over the claim's process, want none (relaunchRefused)")
		}
		store.failing = false

		r.pass("sweep")
		again := r.wantWaitingWake(WakePluginRefresh)
		r.queueTask()
		r.reportActivity("async-job")
		reported := r.clock.Now()
		r.mark()
		r.advance(again.At.Sub(r.clock.Now()))

		r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
	})

	t.Run("retry-no-process", func(t *testing.T) {
		h, _ := refreshRetryArmed(t)
		queueAhead(h, 4)
		h.advance(testProbe)
		h.wantWaitingWake(WakePluginRefresh)
		h.advanceToTurn(h.m)
		h.wantStarts(h.token, 2)
		if lines := h.records.of(workHoldLine); len(lines) != 0 {
			t.Errorf("logged %d hold lines, want none: the retry lets no process go", len(lines))
		}
	})

	t.Run("pause", func(t *testing.T) {
		flag := &pauseFlag{}
		gate := newFakeAdmitter()
		h := pacedHarness(t, wakeRate, func(d *Deps) {
			d.RefreshGate = gate
			stops := &stopTransaction{store: d.Store.(*memStore)}
			d.Paused, d.PauseStopped = flag.Paused, stops.PauseStopped
		})
		h.reach(StateIdle)
		h.m.deps.PluginContract = refreshContract
		h.m.deps.PluginRelaunchable = true
		r := &refreshHoldRig{harness: h, gate: gate}
		r.reportActivity()
		flag.set(7)
		r.pass("sweep")
		if ws := readWake(r.m); !ws.held || ws.kind != WakePluginRefresh || ws.pause != 7 {
			t.Fatalf("the refresh raised while paused is %+v, want a plugin-refresh wake the pause's gate holds", ws)
		}
		r.queueTask()
		r.reportActivity("async-job")
		reported := r.clock.Now()
		flag.set(0)
		r.mark()
		r.must(ResumePause{Claim: r.token, Pause: 7})
		waiting := r.wantWaitingWake(WakePluginRefresh)
		r.advance(waiting.At.Sub(r.clock.Now()))

		r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
	})

	t.Run("delivery", func(t *testing.T) {
		const task = "look at the production check"
		r := newRefreshHoldRig(t, StateIdle)
		r.reportActivity()
		r.pass("sweep")
		r.wantWaitingWake(WakePluginRefresh)
		r.advance(wakePart)
		r.reportActivity("async-job")
		reported := r.clock.Now()
		r.mark()

		r.must(RequestDeliver{Claim: r.token, Task: task})

		r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
		if p := r.pending(); p.Task != task || !p.DeliveredAt.IsZero() {
			t.Errorf("the operator's task is %+v, want %q held back for the process that replaces this one", p, task)
		}
	})

	t.Run("dropped-retry", func(t *testing.T) {
		h, _ := refreshRetryArmed(t)
		queueAhead(h, 4)
		h.advance(testProbe)
		h.wantWaitingWake(WakePluginRefresh)
		if c := h.claim(); c.Locator != nil {
			t.Fatalf("the retry's wake waits over the process %+v, want none: its launch let the process go", c.Locator)
		}

		h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

		h.wantStarts(h.token, 2)
		if lines := h.records.of(workHoldLine); len(lines) != 0 {
			t.Errorf("logged %d hold lines, want none: the operator's retry lets no process go", len(lines))
		}
	})
}

// An initial registration of a stale process keeps its decision from before the hold, also when
// its relaunch parks in the pacing: no report can exist at that process's launch, since the launch
// cleared the activity columns and no secret existed before the registration answered one, so the
// turn of the wake it raises reads no hold (runWake). The process the registration refuses exits,
// which decides nothing while its relaunch waits (judge). The first stale registration's
// relaunch is uncharged; the second one in a row is charged once, at the registration, and its
// wake's turn relaunches the claim with nothing more charged (staleRegistration,
// relaunchAfterFailure). No report is written.
func TestAPacedStaleInitialRegistrationRelaunchesAtItsWakeAsBefore(t *testing.T) {
	t.Parallel()
	// registerStale is the process's first registration of its launch, on the contract it
	// speaks: refused, naming both contracts.
	registerStale := func(h *harness) {
		h.t.Helper()
		h.connect()
		var refusal claim.Refusal
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})
		if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
			h.t.Fatalf("the stale initial registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
		}
	}
	// relaunchedAtItsWake is the relaunch the refused registration raised, parked over the
	// refused process; that process exits, and the wake's turn starts the claim's starts-th
	// process, with the claim charged as budgets says.
	relaunchedAtItsWake := func(h *harness, starts int, budgets Budgets) {
		h.t.Helper()
		waiting := h.wantWaitingWake(WakeLaunch)
		h.wantBudgets(budgets)
		h.observe(runtime.Gone)
		h.wantWakeDueAt(waiting)
		h.advance(waiting.At.Sub(h.clock.Now()))
		h.wantState(StateLaunching)
		h.wantStarts(h.token, starts)
		h.wantBudgets(budgets)
		if got := h.claim().PluginRelaunchFor; got != refreshContract {
			h.t.Fatalf("the relaunched claim is marked for %d, want %d", got, refreshContract)
		}
		if lines := h.records.of(workHoldLine); len(lines) != 0 {
			h.t.Fatalf("logged %d hold lines, want none: an initial registration's wake reads no hold", len(lines))
		}
	}
	// first is a claim of a paced daemon whose launch spent the limiter's burst, so the relaunch
	// its first stale registration raises parks, run to that relaunch.
	first := func(t *testing.T) *harness {
		t.Helper()
		h := pacedHarness(t, wakeRate)
		h.m.deps.PluginContract = refreshContract
		h.m.deps.PluginRelaunchable = true
		h.launch()
		registerStale(h)
		relaunchedAtItsWake(h, 2, Budgets{})
		return h
	}

	t.Run("first", func(t *testing.T) {
		first(t)
	})
	t.Run("charged", func(t *testing.T) {
		h := first(t)
		registerStale(h)
		relaunchedAtItsWake(h, 3, Budgets{LaunchFailures: 1})
	})
}

// A refresh admitted while the process said nothing runs, whose process reports running work
// inside the wait, replaces nothing at its wake's turn: the wake is spent, the credit goes back,
// the watchers of the process are armed again (watchAgain: the bound the acknowledged prompt
// waits for its turn on, which the park disarmed), and the claim is still stale, which is the
// refresh it is still owed. The same holds for the two wakes a stale registration parks: the
// first one's uncharged relaunch (WakeLaunch with the plugin intent) and the charged one's
// (relaunchAfterFailure, letting its process go as endStalePlugin).
func TestARefreshWhoseClaimReportsBackgroundWorkInsideTheWaitRelaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// park raises the replacement over the claim, whose process has reported that nothing
		// runs, and answers the wake it parks.
		park func(r *refreshHoldRig) WakeWaiting
		// asks is what the gate was asked by the end of the row.
		asks refreshAsks
		// budgets is the claim's budgets at the end of the row.
		budgets Budgets
	}{
		{name: "the lane's refresh", park: func(r *refreshHoldRig) WakeWaiting {
			r.pass("sweep")
			return r.wantWaitingWake(WakePluginRefresh)
		}, asks: refreshAsks{asked: 1, granted: 1, released: 1}},
		{name: "the first stale registration's relaunch", park: func(r *refreshHoldRig) WakeWaiting {
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				r.t.Fatalf("the stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			return r.wantWaitingWake(WakeLaunch)
		}},
		{name: "the charged registration's relaunch", park: func(r *refreshHoldRig) WakeWaiting {
			// A relaunch onto this daemon's contract already ran for this claim, so its next
			// stale registration is charged (staleRegistration, relaunchAfterFailure).
			r.m.mu.Lock()
			r.m.claim.PluginRelaunchFor = refreshContract
			r.m.mu.Unlock()
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				r.t.Fatalf("the charged stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			return r.wantWaitingWake(WakeLaunch)
		}, budgets: Budgets{LaunchFailures: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRefreshHoldRig(t, StateReady)
			// The task is sent and its prompt acknowledged before the daemon's contract moves,
			// which arms the bound the park disarms (acked, waitOnMachine).
			r.m.deps.PluginContract = r.claim().PluginContract
			r.must(RequestDeliver{Claim: r.token, Task: "implement the plan", Row: 7})
			acked := r.wantPrompts(1)[0].DeliveryID
			r.m.deps.PluginContract = refreshContract
			r.reportActivity()

			waiting := tc.park(r)
			if _, awaiting := r.m.timers[TimerTurn]; awaiting {
				t.Fatal("the park left the turn bound of the process it replaces armed, want it disarmed")
			}
			r.reportActivity("async-job")
			reported := r.clock.Now()
			r.mark()

			r.advance(waiting.At.Sub(r.clock.Now()))

			r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
			if p := r.pending(); p.ID != acked {
				t.Errorf("the claim holds %+v, want the task %s its process was already working", p, acked)
			}
			if _, awaiting := r.m.timers[TimerTurn]; !awaiting {
				t.Error("the acknowledged prompt the held wake kept waits for its turn on nothing, want the bound armed again")
			}
			r.gate.wantAsks(t, "the held wake", tc.asks)
			r.wantBudgets(tc.budgets)
		})
	}
}

// A stale re-registration in a turn is accepted, with no refusal for the plugin to exit on and no
// relaunch inside the turn: the relaunch waits for the turn's end (holdStaleRelaunch), and at that
// end, with the process's report that nothing runs, it is raised once through the gate and its
// wake's turn replaces the process.
func TestAStaleReregistrationInATurnIsAcceptedAndRelaunchedAtTheTurnsEnd(t *testing.T) {
	t.Parallel()
	r := newRefreshHoldRig(t, StateWorking)
	r.mark()

	if err := r.reregister(); err != nil {
		t.Fatalf("the stale re-registration in a turn = %v, want it accepted", err)
	}

	r.wantState(StateWorking)
	r.wantTurnHeld("registration")
	if c := r.claim(); c.PluginContract != staleContract {
		t.Errorf("the claim records contract %d, want the %d the re-registration declared", c.PluginContract, staleContract)
	}

	r.reportActivity()
	r.must(StreamTurnEnd{Claim: r.token})

	r.gate.wantAsks(t, "the turn's end raising the held relaunch", refreshAsks{asked: 1, granted: 1})
	r.wantRelaunchedAtItsWake(WakePluginRefresh)
	r.wantBudgets(Budgets{})
	if c := r.claim(); c.PluginRelaunchFor != refreshContract {
		t.Errorf("the claim after the relaunch is marked for %d, want %d", c.PluginRelaunchFor, refreshContract)
	}
}

// The machine fences a stale claim's activity report as it fences a ready (fence, fenceRequest): a
// report naming the generation the claim has left, and one naming another session than the claim
// records, are each refused claim.InvalidSecret with the fence's own reason (claim.StaleGeneration,
// claim.SameAgentRefusal), and write nothing: the report the current launch's process sent stands.
// internal/api's secret check reaches neither: it authenticates the claim's current secret and hands
// the machine the generation it read with it and the session the request names (internal/api's
// activity, storeStaleActivity), so a relaunch between that check and this decision, or a request
// that names another session with the secret, is the machine's to refuse.
func TestTheMachineFencesAnActivityReportByItsLaunchAndItsSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// generation is the launch the report names, over the claim relaunched once.
		generation func(h *harness) uint64
		session    string
		reason     error
	}{
		{name: "the generation the claim has left", generation: func(h *harness) uint64 { return h.generation() - 1 },
			session: session, reason: claim.StaleGeneration},
		{name: "another session", generation: (*harness).generation, session: "ses_intruder", reason: claim.SameAgentRefusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			// The process dies and the claim's relaunch brings its session back on the next launch,
			// whose process reports an async job of its own running.
			h.observe(runtime.Gone)
			h.relaunched()
			h.reportActivity("async-job")
			kept := h.clock.Now()

			err := h.handle(RequestActivity{Claim: h.token, Generation: row.generation(h), Session: row.session,
				Activity: claim.SessionActivity{At: kept.Add(time.Second)}})

			if !errors.Is(err, claim.InvalidSecret) || !errors.Is(err, row.reason) {
				t.Errorf("the report of %s = %v, want claim.InvalidSecret with the fence's reason %v", row.name, err, row.reason)
			}
			h.wantStoredReport(ActivityReport{At: kept, Background: true, Kinds: []string{"async-job"}})
		})
	}
}

// A store that refuses the write of a stale claim's activity report answers the machine an error
// that is no claim.InvalidSecret, so internal/api answers the report 500 rather than the refusal a
// process reads as a secret it no longer holds (storeStaleActivity, claimFailure), and the report
// is not written: the one the process sent before stands.
func TestAStoreThatRefusesAReportsWriteAnswersAFailureAndWritesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.reportActivity("async-job")
	kept := h.clock.Now()
	refused := errors.New("the claim store refused the activity write")
	h.store.fail("PutClaimActivity", refused)

	err := h.handle(RequestActivity{Claim: h.token, Generation: h.generation(), Session: session,
		Activity: claim.SessionActivity{At: kept.Add(time.Second)}})

	if !errors.Is(err, refused) || errors.Is(err, claim.InvalidSecret) {
		t.Errorf("the report the store refused to write = %v, want the store's failure and no claim.InvalidSecret", err)
	}
	h.wantStoredReport(ActivityReport{At: kept, Background: true, Kinds: []string{"async-job"}})
}
