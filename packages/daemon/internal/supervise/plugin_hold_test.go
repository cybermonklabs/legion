package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const holdLine = "supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported"

const turnHoldLine = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"

const overturnedLine = "supervise: the fact this claim's plugin refresh was raised for is gone; its relaunch is left to the next stale-plugin pass"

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
	worker := fixture(StateIdle)
	worker.LastTurnStart = lastTurn
	working := fixture(StateWorking)
	working.LastTurnStart = lastTurn
	ready := fixture(StateReady)
	noProcess := worker
	noProcess.Locator = nil
	ended := worker
	ended.ProcessEnded = EndedProcess{At: lastTurn.Add(time.Second), Generation: ended.Generation, Incarnation: ended.Locator.Incarnation}
	endedInTurn := working
	endedInTurn.ProcessEnded = EndedProcess{At: lastTurn.Add(time.Second), Generation: endedInTurn.Generation, Incarnation: endedInTurn.Locator.Incarnation}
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
		{name: "none", claim: worker, want: HoldUnreported},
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
		{name: "process-ended", claim: ended, report: running(lastTurn), readErr: errActivityRead, want: HoldNone},
		{name: "process-ended-in-turn", claim: endedInTurn, report: running(lastTurn), readErr: errActivityRead, want: HoldTurn},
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

type holdRig struct {
	*harness
	gate        *fakeAdmitter
	kept        runtime.Locator
	started     int
	prompted    int
	budgets     Budgets
	relaunchFor int
	turnLines   int
	task        string
}

func newHoldRig(t *testing.T, state ClaimState) *holdRig {
	t.Helper()
	h, gate := gatedHarness(t, wakeRate)
	h.reach(state)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	return &holdRig{harness: h, gate: gate}
}

func (r *holdRig) queueTask() {
	r.t.Helper()
	r.must(RequestDeliver{Claim: r.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	p := r.pending()
	if !p.DeliveredAt.IsZero() {
		r.t.Fatalf("the task handed to the stale claim is %+v, want it held back unsent", p)
	}
	r.task = p.ID
}

func (r *holdRig) mark() {
	r.t.Helper()
	c := r.claim()
	r.kept, r.started, r.prompted = r.locator(), r.starts(r.token), len(r.prompts())
	r.budgets, r.relaunchFor = c.Budgets, c.PluginRelaunchFor
	r.turnLines = len(r.records.of(turnHoldLine))
}

func (r *holdRig) pass(trigger string) {
	r.t.Helper()
	r.mustRefreshPass(r.gate, trigger)
}

func (r *holdRig) reregister() error {
	return r.handle(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})
}

func (r *holdRig) reportsThroughTheMachine() error {
	return r.handle(RequestActivity{Claim: r.token, Generation: r.generation(), Session: session,
		Activity: claim.SessionActivity{At: r.clock.Now()}})
}

func (h *harness) wantStoredReport(want ActivityReport) {
	h.t.Helper()
	report, held, err := h.store.ClaimActivity(h.ctx, h.token, h.generation())
	if err != nil || !held || !report.At.Equal(want.At) || report.Background != want.Background || !slices.Equal(report.Kinds, want.Kinds) {
		h.t.Errorf("the store holds the report %+v (held %v, error %v) of launch %d, want %+v",
			report, held, err, h.generation(), want)
	}
}

func (r *holdRig) ownTurn() {
	r.t.Helper()
	r.advance(time.Second)
	r.must(StreamTurnStart{Claim: r.token})
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	r.wantState(StateIdle)
}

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

func TestAnUnorderedStaleReregistrationKeepsItsLaunchUntilALaterSweep(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateIdle} {
		for _, paced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/paced=%t", state, paced), func(t *testing.T) {
				r := newHoldRig(t, state)
				if !paced {
					r.m.deps.WakePace = WakePace{}
				}
				r.reportActivity()
				r.mark()
				live, generation := r.liveUntilStopped()
				before := r.claim()
				report := ActivityReport{At: r.clock.Now()}
				notices := 0
				r.m.deps.Registered = func(_ context.Context, c Claim) {
					notices++
					stored := r.store.load(r.token)
					if string(stored.CapabilityHash) != "renewed" || stored.SessionFile != "/state/sessions/again.jsonl" ||
						c.Generation != generation || c.Locator == nil || *c.Locator != live {
						t.Errorf("registration was announced before its capability and file were durable: notice %+v, stored %+v", c, stored)
					}
				}
				r.must(RequestRegister{Claim: r.token, Generation: generation, Session: session,
					SessionFile: "/state/sessions/again.jsonl", CapabilityHash: []byte("renewed"),
					PluginContract: staleContract, RefreshUnordered: true})

				r.wantNothingReplaced()
				r.wantCalls("Stop", 0)
				r.wantCalls("Resume", 0)
				r.gate.wantAsks(t, "unordered registration", refreshAsks{})
				r.wantStoredReport(report)
				for where, c := range map[string]Claim{"machine": r.claim(), "store": r.store.load(r.token)} {
					if c.Generation != generation || c.State != state || c.Session != before.Session ||
						c.SessionFile != "/state/sessions/again.jsonl" || string(c.CapabilityHash) != "renewed" ||
						!c.LastTurnStart.Equal(before.LastTurnStart) {
						t.Errorf("%s did not preserve the launch and renew its registration: %+v", where, c)
					}
				}
				if notices != 1 {
					t.Fatalf("registration produced %d notices, want one", notices)
				}

				r.pass("sweep")
				if paced {
					r.wantRelaunchedAtItsWake(WakePluginRefresh)
				}
				r.wantStoppedOnceBeforeItsResume(live, generation, before.Budgets)
				r.must(StalePlugin{Claim: r.token, Trigger: "sweep"})
				r.wantStarts(r.token, r.started+1)
				if notices != 1 {
					t.Fatalf("later sweeps repeated registration: %d notices", notices)
				}
			})
		}
	}
}

func TestAnUnorderedStaleReregistrationCannotReactivateAParkedRefresh(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateIdle)
	r.reportActivity()
	r.mark()
	live, generation := r.liveUntilStopped()
	r.pass("sweep")
	waiting := r.wantWaitingWake(WakePluginRefresh)
	r.clock.setNow(waiting.At)
	r.must(RequestRegister{Claim: r.token, Generation: generation, Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("renewed"), PluginContract: staleContract,
		RefreshUnordered: true})

	r.wantWakeDueAt(waiting)
	r.wantStarts(r.token, r.started)
	r.wantCalls("Stop", 0)
	r.wantCalls("Resume", 0)
	r.wantBudgets(r.budgets)
	if c := r.claim(); c.Generation != generation || c.Locator == nil || *c.Locator != live ||
		string(c.CapabilityHash) != "renewed" {
		t.Fatalf("unordered registration revived or lost the parked launch: %+v", c)
	}
	r.gate.wantAsks(t, "the parked refresh after unordered registration", refreshAsks{asked: 1, granted: 1})

	r.advance(0)
	r.wantStoppedOnceBeforeItsResume(live, generation, r.budgets)
	r.must(StalePlugin{Claim: r.token, Trigger: "sweep"})
	r.wantStarts(r.token, r.started+1)
}

func TestAnUnorderedRegistrationStillValidatesAndActivatesItsSession(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateIdle)
	r.m.deps.WakePace = WakePace{}
	r.reportActivity()
	r.mark()
	before := r.claim()
	r.m.deps.PaneDataDirs = func(Claim) []string { return []string{"/state"} }
	activated, notified := 0, 0
	r.m.deps.Runtime = registrationRuntime{Runtime: r.rt, prepare: func(adoption runtime.SessionAdoption) (func(context.Context) error, error) {
		if adoption.SessionFile != sessionFile || adoption.PreviousSessionFile != before.SessionFile ||
			adoption.Generation != before.Generation || adoption.Session != before.Session {
			return nil, claim.SameAgentRefusal
		}
		return func(context.Context) error {
			if c := r.store.load(r.token); string(c.CapabilityHash) != "renewed" || c.Generation != before.Generation {
				t.Errorf("activation preceded durable capability renewal: %+v", c)
			}
			activated++
			return nil
		}, nil
	}}
	r.m.deps.Registered = func(context.Context, Claim) {
		notified++
		if activated != 1 {
			t.Errorf("registration notice preceded activation: %d activations", activated)
		}
	}
	req := RequestRegister{Claim: r.token, Generation: before.Generation, Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("renewed"), PluginContract: staleContract,
		RefreshUnordered: true}
	for _, tc := range []struct {
		name string
		edit func(*RequestRegister)
		want error
	}{
		{name: "generation", edit: func(req *RequestRegister) { req.Generation++ }, want: claim.StaleGeneration},
		{name: "session", edit: func(req *RequestRegister) { req.Session = "ses_foreign" }, want: claim.SameAgentRefusal},
		{name: "file", edit: func(req *RequestRegister) { req.SessionFile = "/outside/session.jsonl" },
			want: claim.SessionFileOutsideThePanesData("/outside/session.jsonl", []string{"/state"})},
		{name: "adoption", edit: func(req *RequestRegister) { req.SessionFile = "/state/sessions/foreign.jsonl" },
			want: claim.SameAgentRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrong := req
			tc.edit(&wrong)
			if err := r.handle(wrong); !errors.Is(err, tc.want) {
				t.Fatalf("invalid unordered registration = %v, want %v", err, tc.want)
			}
			if c := r.store.load(r.token); c.SessionFile != before.SessionFile ||
				!slices.Equal(c.CapabilityHash, before.CapabilityHash) || activated != 0 || notified != 0 {
				t.Fatalf("invalid registration changed or activated its session: %+v, activations %d, notices %d", c, activated, notified)
			}
		})
	}
	r.must(req)
	r.wantNothingReplaced()
	if activated != 1 || notified != 1 {
		t.Fatalf("valid unordered registration made %d activations and %d notices, want one each", activated, notified)
	}
}

func TestAnUnorderedRegistrationDoesNotHoldInitialOrControllerRelaunches(t *testing.T) {
	t.Parallel()
	t.Run("unrelated-restart", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity("async-job")
		r.mark()
		r.observe(runtime.StaleAddress)
		waiting := r.wantWaitingWake(WakeLaunch)
		r.must(RequestRegister{Claim: r.token, Generation: r.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("renewed"), PluginContract: staleContract,
			RefreshUnordered: true})
		r.wantWakeDueAt(waiting)
		r.advance(waiting.At.Sub(r.clock.Now()))
		r.wantStarts(r.token, r.started+1)
		r.wantBudgets(r.budgets)
	})
	t.Run("initial-and-pending-initial", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
		h.launch()
		h.connect()
		req := RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract,
			RefreshUnordered: true}
		wantStaleRefusal(t, h.handle(req))
		waiting := h.wantWaitingWake(WakeLaunch)
		budgets := h.claim().Budgets
		wantStaleRefusal(t, h.handle(req))
		h.wantWakeDueAt(waiting)
		h.wantBudgets(budgets)
		h.advance(waiting.At.Sub(h.clock.Now()))
		h.wantStarts(h.token, 2)
		h.wantBudgets(budgets)
	})
	t.Run("controller", func(t *testing.T) {
		h := newHarnessOf(t, controllerClaim())
		h.reach(StateIdle)
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
		live, generation := h.liveUntilStopped()
		wantStaleRefusal(t, h.handle(RequestRegister{Claim: h.token, Generation: generation, Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("renewed"), PluginContract: staleContract,
			RefreshUnordered: true}))
		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{})
	})
}

func TestATurnEndRefreshWaitsForTheFactsAheadOfItsMemberIntent(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateWorking)
	r.mark()
	live, generation := r.liveUntilStopped()
	queued := make(chan StalePlugin, 2)
	r.m.OnRefreshPost(func(stale StalePlugin) { queued <- stale })
	if err := r.reregister(); err != nil {
		t.Fatalf("stale registration during the turn: %v", err)
	}
	r.reportActivity()
	r.must(StreamTurnEnd{Claim: r.token})
	r.wantState(StateIdle)
	if waiting := r.m.View().WakeWaiting; waiting != nil || r.starts(r.token) != r.started {
		t.Fatalf("turn-end refresh acted before its member intent: wake %+v, starts %d", waiting, r.starts(r.token))
	}
	r.wantNothingReplaced()
	r.wantCalls("Stop", 0)
	r.gate.wantAsks(t, "turn-end deferral", refreshAsks{})
	stale := testwait.Receive(t, "the turn-end refresh intent", queued)

	r.must(StreamTurnStart{Claim: r.token})
	r.must(stale)
	r.wantState(StateWorking)
	r.wantNothingReplaced()
	r.wantCalls("Stop", 0)
	r.gate.wantAsks(t, "intent behind the next turn start", refreshAsks{})
	r.reportActivity()
	r.must(StreamTurnEnd{Claim: r.token})
	r.must(testwait.Receive(t, "the refresh intent after the next turn", queued))
	r.wantRelaunchedAtItsWake(WakePluginRefresh)
	r.wantStoppedOnceBeforeItsResume(live, generation, r.budgets)
	r.gate.wantAsks(t, "one refresh after both turns", refreshAsks{asked: 1, granted: 1, released: 1})
	select {
	case extra := <-queued:
		t.Fatalf("turn settlement duplicated its refresh intent: %+v", extra)
	default:
	}
}

func TestATurnEndRefreshIntentCannotReplaceAnotherLaunch(t *testing.T) {
	t.Parallel()
	for _, fence := range []string{"generation", "incarnation"} {
		t.Run(fence, func(t *testing.T) {
			r := newHoldRig(t, StateWorking)
			queued := make(chan StalePlugin, 1)
			r.m.OnRefreshPost(func(stale StalePlugin) { queued <- stale })
			if err := r.reregister(); err != nil {
				t.Fatalf("stale registration during the turn: %v", err)
			}
			r.reportActivity()
			r.must(StreamTurnEnd{Claim: r.token})
			stale := testwait.Receive(t, "the old launch's refresh intent", queued)
			r.m.mu.Lock()
			if fence == "generation" {
				r.m.claim.Generation++
			} else {
				loc := *r.m.claim.Locator
				loc.Incarnation = "successor-process"
				r.m.claim.Locator = &loc
			}
			err := r.m.persist(r.ctx)
			r.m.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			r.reportActivity()
			r.mark()
			before := r.claim()
			r.must(stale)
			r.wantNothingReplaced()
			r.wantCalls("Stop", 0)
			r.wantCalls("Resume", 0)
			r.gate.wantAsks(t, "the old launch's refresh intent", refreshAsks{})
			if c := r.claim(); c.Generation != before.Generation {
				t.Fatalf("old intent moved generation %d to %d", before.Generation, c.Generation)
			}
		})
	}
}

func TestAHoldOnlyRefreshRetainsATurnWithoutPermissionToReplaceAnIdleProcess(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			r := newHoldRig(t, state)
			r.reportActivity()
			r.mark()
			live, generation := r.liveUntilStopped()
			r.must(StalePlugin{Claim: r.token, Trigger: "sweep", Generation: generation,
				Incarnation: live.Incarnation, HoldOnly: true})
			r.wantCalls("Stop", 0)
			r.wantCalls("Resume", 0)
			r.gate.wantAsks(t, "hold-only refresh", refreshAsks{})
			if state == StateIdle {
				r.wantNothingReplaced()
				if r.m.staleRelaunch != nil {
					t.Fatal("an idle hold-only request retained a turn-end refresh")
				}
				r.pass("sweep")
			} else {
				r.wantTurnHeld("sweep")
				r.must(StreamTurnEnd{Claim: r.token})
			}
			r.wantRelaunchedAtItsWake(WakePluginRefresh)
			r.wantStoppedOnceBeforeItsResume(live, generation, r.budgets)
			r.gate.wantAsks(t, "the later eligible refresh", refreshAsks{asked: 1, granted: 1, released: 1})
		})
	}
}

func TestAnUnorderedStaleReregistrationRetainsItsTurnEndRefresh(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateWorking)
	r.mark()
	live, generation := r.liveUntilStopped()
	r.must(RequestRegister{Claim: r.token, Generation: generation, Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("renewed"), PluginContract: staleContract,
		RefreshUnordered: true})
	r.wantTurnHeld("registration")
	r.reportActivity()
	r.must(StreamTurnEnd{Claim: r.token})
	r.wantRelaunchedAtItsWake(WakePluginRefresh)
	r.wantStoppedOnceBeforeItsResume(live, generation, r.budgets)
}

// Every launch that starts a stale-plugin replacement reads the hold at its turn, whatever lets
// that turn come: a relaunch refused at its turn and raised again, the turn a project pause's end
// lets out, and an operator's task over the parked launch, each over a claim whose process
// reports running work by then. A launch over a claim that records no process reads no hold,
// since it lets no process go: the retry of a launch whose write failed after its let-go, and an
// operator's retry of the wake such a retry parked, start their launch with no report written.
func TestEveryLaunchOfAStalePluginReplacementReadsTheHoldFirst(t *testing.T) {
	t.Parallel()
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

		r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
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
			d.Paused = flag.Paused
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

		r.wantHeld(HoldBackground, "wake", ActivityReport{At: reported, Kinds: []string{"async-job"}}, nil)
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
		waiting := r.wantWaitingWake(WakePluginRefresh)
		r.advance(waiting.At.Sub(r.clock.Now()))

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

		h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})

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
	t.Parallel()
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
		name    string
		park    func(r *holdRig) WakeWaiting
		asks    refreshAsks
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
		name       string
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

func TestARepeatedInitialStaleRegistrationKeepsItsParkedRelaunch(t *testing.T) {
	t.Parallel()
	staleReq := func(h *harness) RequestRegister {
		return RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract}
	}
	for _, tc := range []struct {
		name    string
		charged bool
		repeat  bool
	}{
		{name: "uncharged-repeated", repeat: true},
		{name: "charged-repeated", charged: true, repeat: true},
		{name: "silent-after-first-refusal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
			h.launch()
			h.connect()
			if tc.charged {
				h.m.mu.Lock()
				h.m.claim.PluginRelaunchFor = refreshContract
				h.m.mu.Unlock()
			}
			want := claim.StalePluginContract(staleContract, refreshContract)
			var refusal claim.Refusal
			if err := h.handle(staleReq(h)); !errors.As(err, &refusal) || refusal != want {
				t.Fatalf("first registration = %v, want %v", err, want)
			}
			waiting, budgets := h.wantWaitingWake(WakeLaunch), h.claim().Budgets
			if tc.repeat {
				if err := h.handle(staleReq(h)); !errors.As(err, &refusal) || refusal != want {
					t.Fatalf("repeated initial registration = %v, want %v", err, want)
				}
				h.wantBudgets(budgets)
				h.wantWakeDueAt(waiting)
			}
			h.advance(waiting.At.Sub(h.clock.Now()))
			h.wantStarts(h.token, 2)
			h.wantBudgets(budgets)
		})
	}
}

func TestAHeldStaleReregistrationKeepsUnrelatedRestartsAndHoldsRefreshWakes(t *testing.T) {
	t.Parallel()
	restartContinues := func(t *testing.T, r *holdRig) {
		t.Helper()
		waiting := r.wantWaitingWake(WakeLaunch)
		if err := r.reregister(); err != nil {
			t.Fatalf("re-registration while unrelated restart waits = %v, want accepted", err)
		}
		r.advance(waiting.At.Sub(r.clock.Now()))
		if got := r.starts(r.token) - r.started; got != 1 {
			t.Fatalf("waiting restart ran %d times, want 1", got)
		}
	}

	t.Run("changed-address-restart-continues", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.mark()
		r.reportActivity("async-job")
		r.observe(runtime.StaleAddress)
		restartContinues(t, r)
	})

	t.Run("stalled-turn-restart-continues", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.deps.PluginRelaunchable = true
		stepped := h.clock.Now().Add(-backstopBound - time.Minute)
		working := stalePluginClaim(wakeClaim(secondToken, StateWorking), h.deps.PluginContract)
		working.State = StateWorking
		working.Step = StepRecord{At: stepped, TurnStartedAt: stepped, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: stepped}
		working.Pending = &Delivery{ID: "outbox:7", Task: "implement the plan", QueuedAt: stepped, DeliveredAt: stepped, ConfirmedAt: stepped}
		stalled := h.machineFor(working)
		h.must(RequestSpawn{Claim: h.token})
		h.mustPostTo(stalled, StallBackstop{Claim: secondToken, Bound: backstopBound, Deadline: stepped.Add(backstopBound), Step: working.Step})
		if w := stalled.View().WakeWaiting; w == nil || w.Kind != WakeLaunch {
			t.Fatalf("backstop restart is not waiting: %+v", w)
		}
		c := stalled.Claim()
		err := stalled.Handle(h.ctx, RequestRegister{Claim: secondToken, Generation: c.Generation, Session: c.Session,
			SessionFile: c.SessionFile, CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1})
		if err != nil {
			t.Fatalf("held stale re-registration over stalled-turn restart = %v, want accepted", err)
		}
		h.clock.Advance(wakeInterval + wakePart)
		testwait.Returns(t, "the stalled claim's decisions to end", stalled.Wait)
		if n := h.starts(secondToken); n != 1 {
			t.Fatalf("stalled-turn restart made %d starts, want 1", n)
		}
	})

	t.Run("reviewer-moved-head-restart-continues", func(t *testing.T) {
		h := newBareHarness(t)
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
		recorded := &recordedHead{head: "head-1"}
		h.deps.ReviewHead = recorded.answer
		h.specs.setReviewHead("head-1")
		c := queuedClaim()
		c.Token, c.Role = "legion-LEGION-209-reviewer", claim.RoleReviewer
		h.token = c.Token
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.reach(StateIdle)
		h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = refreshContract, true
		r := &holdRig{harness: h, gate: newFakeAdmitter()}
		r.mark()
		r.reportActivity("async-job")
		recorded.set("head-2")
		h.specs.setReviewHead("head-2")
		h.must(ReviewHeadMoved{Claim: h.token, Generation: h.generation(), Head: "head-2"})
		restartContinues(t, r)
	})

	t.Run("waiting-sweep-refresh-still-held", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.reportActivity()
		r.mark()
		r.pass("sweep")
		waiting := r.wantWaitingWake(WakePluginRefresh)
		r.reportActivity("async-job")
		if err := r.reregister(); err != nil {
			t.Fatalf("re-registration with running work = %v, want accepted", err)
		}
		r.advance(waiting.At.Sub(r.clock.Now()))
		if got := r.starts(r.token) - r.started; got != 0 {
			t.Fatalf("waiting refresh ran %d times over running work, want 0", got)
		}
	})

	t.Run("settled-reregistration-wake-still-held-after-work-starts", func(t *testing.T) {
		r := newHoldRig(t, StateIdle)
		r.mark()
		r.reportActivity()
		var refusal claim.Refusal
		if err := r.reregister(); !errors.As(err, &refusal) {
			t.Fatalf("settled stale re-registration = %v, want refusal", err)
		}
		waiting := r.wantWaitingWake(WakeLaunch)
		r.reportActivity("async-job")
		if err := r.reregister(); err != nil {
			t.Fatalf("re-registration after reporting running work = %v, want accepted", err)
		}
		r.advance(waiting.At.Sub(r.clock.Now()))
		if got := r.starts(r.token) - r.started; got != 0 {
			t.Fatalf("settled re-registration wake ran %d times over running work, want 0", got)
		}
	})

	t.Run("registered-not-ready-with-waiting-refresh", func(t *testing.T) {
		r := newHoldRig(t, StateRegistered)
		r.reportActivity()
		r.mark()
		r.pass("sweep")
		waiting := r.wantWaitingWake(WakePluginRefresh)
		r.reportActivity("async-job")
		if err := r.reregister(); err != nil {
			t.Fatalf("re-registration of registered-not-ready worker with waiting refresh = %v, want accepted", err)
		}
		r.advance(waiting.At.Sub(r.clock.Now()))
		if got := r.starts(r.token) - r.started; got != 0 {
			t.Fatalf("waiting refresh ran %d times over running work, want 0", got)
		}
	})
}

func TestAProcessSeenToHaveDiedDoesNotHoldItsOwnReplacement(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateIdle)
	r.mark()
	r.reportActivity()
	r.pass("sweep")
	waiting := r.wantWaitingWake(WakePluginRefresh)
	r.reportActivity("async-job")
	r.observe(runtime.Gone)
	r.advance(waiting.At.Sub(r.clock.Now()))

	if got := r.starts(r.token) - r.started; got != 1 {
		t.Fatalf("dead worker replacement ran %d times, want 1 (state %s, process ended %t)",
			got, r.claim().State, !r.claim().ProcessEndedAt().IsZero())
	}
	r.wantState(StateLaunching)
	r.wantBudgets(Budgets{})
}
