package supervise

// The replacement hold: an automatic refresh of a stale plugin replaces no process whose own
// report names background work still running, or that has not reported since its last turn
// began, or whose report the store cannot read (ReplacementHold). The machine reads the rule at
// every point that decides such a replacement: the lane's decision for the boot pass, the sweep,
// the turn-end retry and the activity trigger (refreshPlugin), a stale re-registration
// (staleRegistration), and the turn of every parked wake that starts the replacement (runWake).
// A hold parks no wake, takes no credit of the refresh gate, charges nothing and keeps the
// process, its task and the mark of the last relaunch; the claim stays stale, which is the refresh
// still owed, and one line names the hold and what the machine read (holdReplacement). The hold
// for a turn keeps the line it has always had (holdStaleRelaunch). The project controller keeps
// its immediate relaunch; a launch over a claim that records no process reads no hold, since it
// lets no process go; and neither does the wake an initial registration raises, since no report
// can exist at that process's launch.

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// holdLine is the one line a replacement the rule holds writes, for a hold other than a turn's
// (holdReplacement).
const holdLine = "supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported"

// turnHoldLine is the line of a replacement held for the agent's turn (holdStaleRelaunch).
const turnHoldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"

// overturnedLine is the line of a refresh wake whose turn finds the claim current or in a turn
// (runWake).
const overturnedLine = "supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass"

// errActivityRead is the store's failure to read a launch's activity report
// (fail("ClaimActivity")).
var errActivityRead = errors.New("the claim store did not answer the activity read")

// The rule itself, over each reading of the claim and its report, in the order it reads them: a
// claim that records no process is never held, since no launch over it lets a process go; the
// project controller is never held; a claim in a turn is held for that turn; a read the store
// failed is held; no report, a report the store answers as of another launch and a report with no
// time are held as unreported; and a report is read against the claim's last turn's start
// (claim.ReadSessionWork): one read before it is unreported, and one read at or after it holds for
// background work it names running and lets the replacement through where it names none.
func TestReplacementHoldOfEachReading(t *testing.T) {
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
		name     string
		claim    Claim
		report   ActivityReport
		reported bool
		readErr  error
		want     RefreshHold
	}{
		{name: "none", claim: worker, want: HoldUnreported},
		// The store answers a report of another launch as no report (store.Store.ClaimActivity),
		// so the rule reads it unreported whatever the row held.
		{name: "other-generation", claim: worker, report: settled(lastTurn.Add(time.Minute)), want: HoldUnreported},
		{name: "null-at", claim: worker, reported: true, want: HoldUnreported},
		{name: "before-last-turn", claim: worker, report: settled(lastTurn.Add(-time.Nanosecond)), reported: true, want: HoldUnreported},
		{name: "running-before-last-turn", claim: worker, report: running(lastTurn.Add(-time.Nanosecond)), reported: true, want: HoldUnreported},
		{name: "at-last-turn", claim: worker, report: settled(lastTurn), reported: true, want: HoldNone},
		{name: "after-last-turn", claim: worker, report: settled(lastTurn.Add(time.Nanosecond)), reported: true, want: HoldNone},
		{name: "running", claim: worker, report: running(lastTurn), reported: true, want: HoldBackground},
		{name: "settled", claim: worker, report: settled(lastTurn.Add(time.Second)), reported: true, want: HoldNone},
		{name: "ready-with-no-turn", claim: ready, report: settled(epoch), reported: true, want: HoldNone},
		{name: "read-failed", claim: worker, report: settled(lastTurn.Add(time.Second)), reported: true, readErr: errActivityRead,
			want: HoldReadFailed},
		{name: "turn", claim: working, report: running(lastTurn), reported: true, readErr: errActivityRead, want: HoldTurn},
		{name: "no-process", claim: noProcess, report: running(lastTurn), reported: true, readErr: errActivityRead, want: HoldNone},
		{name: "controller-idle", claim: controller, readErr: errActivityRead, want: HoldNone},
		{name: "controller-turn", claim: controllerWorking, report: running(lastTurn), reported: true, readErr: errActivityRead,
			want: HoldNone},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ReplacementHold(row.claim, row.report, row.reported, row.readErr); got != row.want {
				t.Errorf("ReplacementHold(%s claim, %+v, reported %v, error %v) = %q, want %q",
					row.claim.State, row.report, row.reported, row.readErr, got, row.want)
			}
		})
	}
}

// holdRig is one worker claim of a paced daemon whose refresh gate it can read (gatedHarness),
// walked to a state on the harness's contract, which the daemon then moves past: the claim's
// plugin is stale, and the daemon can relaunch onto its own (PluginRelaunchable). The walk spends
// the limiter's burst, so a relaunch the rule lets through parks a wake rather than running where
// it is raised.
type holdRig struct {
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

func newHoldRig(t *testing.T, state ClaimState) *holdRig {
	t.Helper()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(state)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	return &holdRig{harness: h, gate: gate}
}

// queueTask hands the stale claim a task of its issue's own, which the daemon holds back from a
// process whose every `legion` call it refuses (sendPending's staleRefusesClaim): the task a hold
// must keep, unsent, for the process that replaces this one.
func (r *holdRig) queueTask() {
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
func (r *holdRig) mark() {
	r.t.Helper()
	c := r.claim()
	r.kept, r.started, r.prompted = r.locator(), r.starts(r.token), len(r.prompts())
	r.budgets, r.relaunchFor = c.Budgets, c.PluginRelaunchFor
	r.turnLines = len(r.records.of(turnHoldLine))
}

// pass is the daemon's stale-plugin pass over the claim with a credit of the gate, as
// refreshStalePlugins posts a claim it reads idle (refreshPass).
func (r *holdRig) pass(trigger string) {
	r.t.Helper()
	r.mustRefreshPass(r.gate, trigger)
}

// reregister is the recorded session registering again on the contract the process speaks.
func (r *holdRig) reregister() error {
	return r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})
}

// reportsThroughTheMachine is the process's activity report as internal/api sends the report of
// a claim whose plugin is stale: as a request of the machine, which writes it to the store
// (RequestActivity, Deps.PutClaimActivity). It names the kinds of background work running, or
// none running when it names none.
func (r *holdRig) reportsThroughTheMachine(kinds ...string) error {
	return r.handle(RequestActivity{Claim: r.token, Generation: r.generation(), Session: session,
		Activity: claim.SessionActivity{At: r.clock.Now(), BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds}}})
}

// wantStoredReport is the report the store holds for the claim's launch: at, naming running work
// as background says.
func (r *holdRig) wantStoredReport(at time.Time, background bool) {
	r.t.Helper()
	report, held, err := r.store.ClaimActivity(r.ctx, r.token, r.generation())
	if err != nil || !held || !report.At.Equal(at) || report.Background != background {
		r.t.Errorf("the store holds the report %+v (held %v, error %v) of launch %d, want one at %s with background %v",
			report, held, err, r.generation(), at, background)
	}
}

// ownTurn is a turn of the agent's own, a second after the clock stood, which no task of the
// daemon's starts: the claim's last turn then starts after every report it has sent.
func (r *holdRig) ownTurn() {
	r.t.Helper()
	r.advance(time.Second)
	r.must(StreamTurnStart{Claim: r.token})
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	r.wantState(StateIdle)
}

// wantNothingReplaced is the process kept with nothing started over it, no wake left waiting, no
// credit of the gate left out, nothing charged, the mark of the last relaunch as it was, no
// prompt sent, and the task queueTask handed the claim still held back unsent.
func (r *holdRig) wantNothingReplaced() {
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
// error. trigger is "" where the row does not fix the trigger the line names, and then the line
// must still name one.
func (r *holdRig) wantHeld(hold RefreshHold, trigger string, seen ActivityReport, readErr error) {
	r.t.Helper()
	r.wantNothingReplaced()
	if lines := r.records.of(turnHoldLine); len(lines) != r.turnLines {
		r.t.Errorf("logged %d lines that the relaunch waits for the turn, want the %d of before the act: the claim is in no turn",
			len(lines), r.turnLines)
	}
	lines := r.records.of(holdLine)
	if len(lines) != 1 {
		r.t.Fatalf("logged %d lines %q, want one", len(lines), holdLine)
	}
	line := lines[0]
	if line.level != slog.LevelInfo {
		r.t.Errorf("the hold line is at %s, want INFO", line.level)
	}
	c := r.claim()
	wantAttr(r.t, line, "hold", string(hold))
	wantAttr(r.t, line, "generation", c.Generation)
	wantAttr(r.t, line, "reportedAt", seen.At)
	wantAttr(r.t, line, "lastTurnStart", c.LastTurnStart)
	wantAttr(r.t, line, "kinds", seen.Kinds)
	if trigger != "" {
		wantAttr(r.t, line, "trigger", trigger)
	} else if _, ok := line.attr("trigger"); !ok {
		r.t.Error("the hold line names no trigger")
	}
	if readErr == nil {
		if got, ok := line.attr("error"); ok {
			r.t.Errorf("the hold line names the error %v, want none: the read was answered", got)
		}
	} else {
		wantAttr(r.t, line, "error", readErr)
	}
}

// wantTurnHeld is a replacement held for the claim's turn as it always was (holdStaleRelaunch):
// nothing replaced, the relaunch waiting for the turn's end under trigger, and the turn's own line
// once since mark, with no hold line of another kind.
func (r *holdRig) wantTurnHeld(trigger string) {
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
	if lines := r.records.of(holdLine); len(lines) != 0 {
		r.t.Errorf("logged %d hold lines, want none: the hold is the turn's", len(lines))
	}
}

// wantRelaunchedAtItsWake is a replacement the rule let through: a wake of kind waits over the
// process, its turn replaces that process with one start, and no hold line was written.
func (r *holdRig) wantRelaunchedAtItsWake(kind WakeKind) {
	r.t.Helper()
	waiting := r.wantWaitingWake(kind)
	r.advance(waiting.At.Sub(r.clock.Now()))
	r.wantStarts(r.token, r.started+1)
	resumes := r.calls("Resume")
	if len(resumes) == 0 || resumes[len(resumes)-1].Previous == nil || *resumes[len(resumes)-1].Previous != r.kept {
		r.t.Errorf("the relaunch resumed %+v, want the process the claim ran, %+v, replaced", resumes, r.kept)
	}
	if lines := r.records.of(holdLine); len(lines) != 0 {
		r.t.Errorf("logged %d hold lines, want none: the replacement was let through", len(lines))
	}
}

// wantAttr is the attribute key of line at want's value, both printed as the line's reader reads
// them.
func wantAttr(t *testing.T, line loggedRecord, key string, want any) {
	t.Helper()
	got, ok := line.attr(key)
	if !ok {
		t.Errorf("the line %q names no %s", line.message, key)
		return
	}
	if g, w := fmt.Sprint(got.Resolve().Any()), fmt.Sprint(want); g != w {
		t.Errorf("the line %q names %s=%s, want %s", line.message, key, g, w)
	}
}

// Every automatic replacement path reads the hold, one row for each cell of the plan's entry
// point and case cross table that names this test: the boot pass and the sweep (refreshPlugin,
// posted with a credit, which a hold gives back), the turn-end retry (afterTurn), a stale
// re-registration (reregister, staleRegistration), the activity trigger (RequestActivity, and the
// post internal/api makes after it for a claim in no turn) and the turn of a parked wake
// (runWake). Each row reads the outcome of the decision table: a hold replaces nothing and names
// itself once (wantHeld), a turn's hold keeps its own line (wantTurnHeld), and a replacement the
// rule lets through parks the wake the lane always parked (wantRelaunchedAtItsWake). A held
// re-registration is accepted: no refusal, which an old plugin exits on, no relaunch and no
// charge. Beside the cells: a current claim, repeated passes and registrations, the project
// controller, the contracts around the daemon's own, the operator's stop and suspension of a held
// claim, a re-registration over a parked wake, and the one line a hold writes for each change of
// what holds it.
func TestEveryAutomaticReplacementPathReadsTheHold(t *testing.T) {
	type row struct {
		name string
		run  func(t *testing.T)
	}
	var rows []row
	for _, trigger := range []string{"boot", "sweep"} {
		rows = append(rows,
			row{trigger + "/turn", func(t *testing.T) {
				r := newHoldRig(t, StateWorking)
				r.mark()
				r.pass(trigger)
				r.wantTurnHeld(trigger)
			}},
			row{trigger + "/background", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.reportActivity("async-job")
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldBackground, trigger, ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			}},
			row{trigger + "/settled", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.reportActivity()
				r.mark()
				r.pass(trigger)
				r.wantRelaunchedAtItsWake(WakePluginRefresh)
			}},
			row{trigger + "/unreported", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldUnreported, trigger, ActivityReport{}, nil)
			}},
			row{trigger + "/read-failed", func(t *testing.T) {
				r := newHoldRig(t, StateIdle)
				r.queueTask()
				r.reportActivity()
				r.store.fail("ClaimActivity", errActivityRead)
				r.mark()
				r.pass(trigger)
				r.wantHeld(HoldReadFailed, trigger, ActivityReport{}, errActivityRead)
			}},
		)
	}
	rows = append(rows,
		row{"sweep/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("subagent")
			r.mark()
			for range 3 {
				r.pass("sweep")
			}
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"subagent"}}, nil)
			r.gate.wantAsks(t, "three passes over a held claim", refreshAsks{asked: 3, granted: 3, released: 3})
		}},

		// The turn-end retry: the relaunch the claim's turn held is decided again at that turn's
		// end, under the trigger that raised it (afterTurn).
		row{"turn-end/turn", func(t *testing.T) {
			// A turn under a compaction: its end leaves the claim working for the compaction, so
			// the relaunch still waits (turnEnded), and the compaction's end decides it.
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			release, compacted := r.compactHeld()
			r.must(StreamTurnStart{Claim: r.token})
			r.mark()
			r.pass("sweep")
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.wantState(StateWorking)
			r.wantTurnHeld("sweep")
			release()
			if err := <-compacted; err != nil {
				t.Fatalf("the compaction answered %v, want nil", err)
			}
			r.m.Wait()
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"turn-end/background", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity("async-job")
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
		}},
		row{"turn-end/settled", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity()
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"turn-end/unreported", func(t *testing.T) {
			// The process reported before this turn began, and its report of the turn is not in
			// when the turn ends.
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			reported := r.clock.Now()
			r.advance(time.Second)
			r.must(RequestDeliver{Claim: r.token, Task: "implement the plan", ID: "outbox:42", Row: 42, Generation: 7})
			r.must(StreamTurnStart{Claim: r.token})
			r.wantState(StateWorking)
			r.pass("sweep")
			r.mark()
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldUnreported, "sweep", ActivityReport{At: reported}, nil)
		}},
		row{"turn-end/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.pass("sweep")
			r.reportActivity()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantHeld(HoldReadFailed, "sweep", ActivityReport{}, errActivityRead)
		}},

		// A stale re-registration: held, it is accepted, so an old plugin that sent it keeps
		// running; let through, it is refused and relaunched as it always was.
		row{"reregister/turn", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration in a turn = %v, want it accepted", err)
			}
			r.wantTurnHeld("registration")
		}},
		row{"reregister/background", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity("async-job")
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration over background work = %v, want it accepted", err)
			}
			r.wantHeld(HoldBackground, "registration", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
		}},
		row{"reregister/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				t.Fatalf("the stale re-registration of a settled process = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			r.wantRelaunchedAtItsWake(WakeLaunch)
			r.wantBudgets(r.budgets)
		}},
		row{"reregister/unreported", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration of a process that has not reported = %v, want it accepted", err)
			}
			r.wantHeld(HoldUnreported, "registration", ActivityReport{}, nil)
		}},
		row{"reregister/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			if err := r.reregister(); err != nil {
				t.Fatalf("the stale re-registration whose report the store cannot read = %v, want it accepted", err)
			}
			r.wantHeld(HoldReadFailed, "registration", ActivityReport{}, errActivityRead)
		}},
		row{"reregister/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("subagent")
			r.mark()
			for i := range 3 {
				if err := r.reregister(); err != nil {
					t.Fatalf("stale re-registration %d over background work = %v, want it accepted", i+1, err)
				}
			}
			r.wantHeld(HoldBackground, "registration", ActivityReport{At: r.clock.Now(), Kinds: []string{"subagent"}}, nil)
		}},

		// The activity trigger: the machine records the report of a stale claim, and a settled
		// one raises the refresh it is owed, at the turn's end for a claim in a turn and through
		// internal/api's post for a claim in none.
		row{"activity/turn", func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			r.mark()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim in a turn = %v, want it recorded", err)
			}
			r.wantStoredReport(r.clock.Now(), false)
			r.wantTurnHeld("activity")
			r.must(StreamTurnEnd{Claim: r.token})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			if lines := r.logs.lines("relaunching it onto the current plugin", "trigger=activity"); len(lines) != 1 {
				t.Errorf("logged %v, want one relaunch raised by the activity trigger", lines)
			}
		}},
		row{"activity/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.mark()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			r.wantStoredReport(r.clock.Now(), false)
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.gate.wantAsks(t, "the activity trigger's post, which carries no credit", refreshAsks{asked: 1, granted: 1})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
		}},
		row{"activity/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			r.wantStoredReport(r.clock.Now(), false)
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.wantHeld(HoldReadFailed, "activity", ActivityReport{}, errActivityRead)
			r.gate.wantAsks(t, "the held activity post", refreshAsks{})
		}},
		row{"activity/repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.mark()
			for i := range 3 {
				if err := r.reportsThroughTheMachine(); err != nil {
					t.Errorf("settled report %d of a stale claim = %v, want it recorded", i+1, err)
				}
				r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			}
			r.wantStoredReport(r.clock.Now(), false)
			r.gate.wantAsks(t, "three activity posts over one refresh", refreshAsks{asked: 1, granted: 1})
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantWakeLine(r.token, "kind=plugin-refresh")
		}},
		row{"activity/turn-moved", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Errorf("the settled report of a stale claim = %v, want it recorded", err)
			}
			reported := r.clock.Now()
			r.wantStoredReport(reported, false)
			r.ownTurn()
			r.mark()
			r.must(StalePlugin{Claim: r.token, Trigger: "activity"})
			r.wantHeld(HoldUnreported, "activity", ActivityReport{At: reported}, nil)
		}},

		// The turn of a parked wake: admitted while the process said nothing runs, the refresh
		// is decided again where it would let the process go.
		row{"wake/turn", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.must(RequestDeliver{Claim: r.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
			r.must(StreamTurnStart{Claim: r.token})
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantState(StateWorking)
			r.wantStarts(r.token, r.started)
			if lines := r.records.of(overturnedLine); len(lines) != 1 {
				t.Errorf("logged %d lines that the refresh's fact is gone, want one", len(lines))
			}
			if lines := r.records.of(holdLine); len(lines) != 0 {
				t.Errorf("logged %d hold lines, want none: the turn keeps its own line", len(lines))
			}
			r.gate.wantAsks(t, "the wake whose turn found a turn", refreshAsks{asked: 1, granted: 1, released: 1})
		}},
		row{"wake/background", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.queueTask()
			r.reportActivity("subagent")
			reported := r.clock.Now()
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldBackground, "", ActivityReport{At: reported, Kinds: []string{"subagent"}}, nil)
		}},
		row{"wake/settled", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.gate.wantAsks(t, "the refresh that ran its turn", refreshAsks{asked: 1, granted: 1, released: 1})
		}},
		row{"wake/unreported", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			reported := r.clock.Now()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.ownTurn()
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldUnreported, "", ActivityReport{At: reported}, nil)
		}},
		row{"wake/read-failed", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.queueTask()
			r.store.fail("ClaimActivity", errActivityRead)
			r.mark()
			r.advance(waiting.At.Sub(r.clock.Now()))
			r.wantHeld(HoldReadFailed, "", ActivityReport{}, errActivityRead)
		}},

		// A claim whose recorded contract is the daemon's is decided nothing, by a pass or by a
		// registration, whatever it has reported.
		row{"current", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.m.deps.PluginContract = r.claim().PluginContract
			r.mark()
			r.pass("sweep")
			if err := r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
				SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: r.m.deps.PluginContract}); err != nil {
				t.Fatalf("the current re-registration = %v, want it accepted", err)
			}
			r.wantStarts(r.token, r.started)
			if held := r.m.View().WakeWaiting; held != nil {
				t.Errorf("the current claim holds the wake %+v, want none", held)
			}
			for _, message := range []string{holdLine, turnHoldLine} {
				if lines := r.records.of(message); len(lines) != 0 {
					t.Errorf("logged %d lines %q, want none: a current claim is no stale one", len(lines), message)
				}
			}
			r.gate.wantAsks(t, "a pass over a current claim", refreshAsks{asked: 1, granted: 1, released: 1})
		}},

		// Three re-registrations and three passes over a claim held for its background work:
		// nothing is relaunched, charged or marked, and the hold is named once.
		row{"repeated", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			r.reportActivity("async-job")
			r.mark()
			for i := range 3 {
				r.pass("sweep")
				if err := r.reregister(); err != nil {
					t.Fatalf("stale re-registration %d over background work = %v, want it accepted", i+1, err)
				}
			}
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.gate.wantAsks(t, "three passes over a held claim", refreshAsks{asked: 3, granted: 3, released: 3})
		}},

		// The project controller keeps its immediate relaunch, outside the pacing, whatever it
		// has reported and whether or not it is in a turn: its plugin reports no activity.
		row{"controller-idle", func(t *testing.T) { wantControllerRelaunchedAtOnce(t, StateReady) }},
		row{"controller-turn", func(t *testing.T) { wantControllerRelaunchedAtOnce(t, StateWorking) }},

		// The contracts beside the daemon's own: one below it and one above it are stale and
		// held while the process has not reported; the daemon's own is current.
		row{"contract-below", func(t *testing.T) { wantContractHeld(t, 1) }},
		row{"contract-above", func(t *testing.T) { wantContractHeld(t, -1) }},
		row{"contract-equal", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.m.deps.PluginContract = r.claim().PluginContract
			r.mark()
			r.pass("sweep")
			r.wantStarts(r.token, r.started)
			if lines := r.records.of(holdLine); len(lines) != 0 {
				t.Errorf("logged %d hold lines over a claim at the daemon's contract, want none", len(lines))
			}
		}},

		// The operator's stop and suspension of a held claim keep their authority: each stops
		// the process the hold kept, and nothing is relaunched.
		row{"operator-stop", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.must(RequestStop{Claim: r.token, By: SuspendedByOperator})
			if c := r.claim(); c.State != StateRetired || c.Locator != nil {
				t.Errorf("the claim is %s recording %+v, want it retired with the held process let go", c.State, c.Locator)
			}
			r.wantStarts(r.token, r.started)
		}},
		row{"operator-suspend", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			r.pass("sweep")
			r.wantHeld(HoldBackground, "sweep", ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}, nil)
			r.must(RequestSuspend{Claim: r.token, Reason: "the operator drains the tree", By: SuspendedByOperator})
			if c := r.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByOperator || c.Locator != nil {
				t.Errorf("the claim is %s suspended by %q recording %+v, want it suspended by the operator with the held process let go",
					c.State, c.SuspendedBy, c.Locator)
			}
			if stops := r.calls("Suspend"); len(stops) != 1 || stops[0].Locator != r.kept {
				t.Errorf("stopped %+v, want the held process %+v once", stops, r.kept)
			}
			r.wantStarts(r.token, r.started)
		}},

		// A re-registration over the wake a settled claim's refresh parked: the existing refusal,
		// no second relaunch and no charge, and the wake's turn relaunches once (launchWaits).
		row{"reregister-over-wake", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity()
			r.mark()
			r.pass("sweep")
			waiting := r.wantWaitingWake(WakePluginRefresh)
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				t.Fatalf("the re-registration over the parked wake = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			r.wantStarts(r.token, r.started)
			r.wantWakeDueAt(waiting)
			r.wantBudgets(r.budgets)
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantBudgets(r.budgets)
		}},

		// One hold line for each change of what holds the claim, not one for each pass.
		row{"one-line", func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.reportActivity("async-job")
			r.mark()
			for range 3 {
				r.pass("sweep")
			}
			r.ownTurn()
			for range 3 {
				r.pass("sweep")
			}
			r.wantNothingReplaced()
			lines := r.records.of(holdLine)
			if len(lines) != 2 {
				t.Fatalf("logged %d hold lines over six passes, want two: one for the background work and one once the turn left it unreported", len(lines))
			}
			wantAttr(t, lines[0], "hold", string(HoldBackground))
			wantAttr(t, lines[1], "hold", string(HoldUnreported))
		}},
	)
	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

// wantControllerRelaunchedAtOnce is the project controller's stale claim in state, with no
// report, relaunched where the pass finds it and outside the pacing, with no hold line.
func wantControllerRelaunchedAtOnce(t *testing.T, state ClaimState) {
	t.Helper()
	h, gate := gatedHarness(t, wakeRate)
	h.deps.PluginContract = refreshContract
	c := stalePluginClaim(controllerClaim(), staleContract)
	c.State = state
	if state == StateWorking {
		c.Pending = &Delivery{ID: "delivery-1", Task: controllerStart, QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
	}
	controller := h.machineFor(c)
	h.must(RequestSpawn{Claim: h.token})

	h.mustPostTo(controller, StalePlugin{Claim: c.Token, Trigger: "sweep"})

	h.wantStarts(c.Token, 1)
	h.wantWakeLine(c.Token, "kind=plugin-refresh", "waited=false", "paced=false")
	for _, message := range []string{holdLine, turnHoldLine} {
		if lines := h.records.of(message); len(lines) != 0 {
			t.Errorf("logged %d lines %q, want none: the controller is never held", len(lines), message)
		}
	}
	gate.wantAsks(t, "the controller's relaunch", refreshAsks{})
}

// wantContractHeld is a claim whose recorded contract is the daemon's less below, whose process
// has not reported, held as unreported by the pass: a contract above the daemon's is as stale as
// one below it.
func wantContractHeld(t *testing.T, below int) {
	t.Helper()
	r := newHoldRig(t, StateIdle)
	r.m.deps.PluginContract = r.claim().PluginContract + below
	r.queueTask()
	r.mark()
	r.pass("sweep")
	r.wantHeld(HoldUnreported, "sweep", ActivityReport{}, nil)
}

// Every launch that starts a stale-plugin replacement reads the hold at its turn, whatever lets
// that turn come: a relaunch refused at its turn and raised again, the turn a project pause's end
// lets out, and an operator's task over the parked launch, each over a claim whose process
// reports running work by then. A launch over a claim that records no process reads no hold,
// since it lets no process go: the retry of a launch whose write failed after its let-go, and an
// operator's retry of the wake such a retry parked, start their launch with no report written.
func TestEveryLaunchOfAStalePluginReplacementReadsTheHoldFirst(t *testing.T) {
	// A refused relaunch over a held claim. No retry on TimerRelaunch is armed over a claim that
	// still records its process: relaunchRefused hands the refusal back without one there, and
	// every caller of relaunchLater runs after letGo or over a claim with no process. So the
	// refused relaunch is raised again by the next pass, and its wake's turn reads the hold.
	t.Run("retry", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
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

		r.wantHeld(HoldBackground, "", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
	})

	t.Run("retry-no-process", func(t *testing.T) {
		h, _ := refreshRetryArmed(t)
		queueAhead(h, 4)
		h.advance(testProbe)
		h.wantWaitingWake(WakePluginRefresh)
		h.advanceToTurn(h.m)
		h.wantStarts(h.token, 2)
		if lines := h.records.of(holdLine); len(lines) != 0 {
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
		r := &holdRig{harness: h, gate: gate}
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

		r.wantHeld(HoldBackground, "", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
	})

	t.Run("delivery", func(t *testing.T) {
		const task = "look at the production check"
		r := newHoldRig(t, StateIdle)
		r.reportActivity()
		r.pass("sweep")
		r.wantWaitingWake(WakePluginRefresh)
		r.advance(wakePart)
		r.reportActivity("async-job")
		reported := r.clock.Now()
		r.mark()

		r.must(RequestDeliver{Claim: r.token, Task: task})

		r.wantHeld(HoldBackground, "", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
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
		if lines := h.records.of(holdLine); len(lines) != 0 {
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
		if lines := h.records.of(holdLine); len(lines) != 0 {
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
	for _, tc := range []struct {
		name string
		// park raises the replacement over the claim, whose process has reported that nothing
		// runs, and answers the wake it parks.
		park func(r *holdRig) WakeWaiting
		// asks is what the gate was asked by the end of the row.
		asks refreshAsks
		// budgets is the claim's budgets at the end of the row.
		budgets Budgets
	}{
		{name: "the lane's refresh", park: func(r *holdRig) WakeWaiting {
			r.pass("sweep")
			return r.wantWaitingWake(WakePluginRefresh)
		}, asks: refreshAsks{asked: 1, granted: 1, released: 1}},
		{name: "the first stale registration's relaunch", park: func(r *holdRig) WakeWaiting {
			var refusal claim.Refusal
			if err := r.reregister(); !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
				r.t.Fatalf("the stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
			}
			return r.wantWaitingWake(WakeLaunch)
		}},
		{name: "the charged registration's relaunch", park: func(r *holdRig) WakeWaiting {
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
			r := newHoldRig(t, StateReady)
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

			r.wantHeld(HoldBackground, "", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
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
	r := newHoldRig(t, StateWorking)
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
