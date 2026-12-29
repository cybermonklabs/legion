package supervise

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	outsideSeeds = 1000
	outsideSteps = 10
)

const (
	faultTakeBackRefused = "the take-back's PutDelivery refused"
	faultClaimRefused    = "the claim's PutClaim refused"
	faultUnknownLanded   = "writes of unknown outcome, landed"
	faultUnknownLost     = "writes of unknown outcome, not landed"
	faultRelaunchRefused = "the relaunch refused by the lifecycle recheck"
)

func TestAnEndFromOutsideHoldsItsInvariantsInRandomOrders(t *testing.T) {
	t.Parallel()
	var reads, acks, displacedReports, turnEnds, turnStarts, held, suspended, earlierReads, earlierSentAgain, sweeps int
	var liveEnds [3]int
	var sweepsAt [5]int
	var results [2]int
	var resultsAfterVerdict, resultsAfterRead int
	for seed := uint64(1); seed <= outsideSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			w := newOutsideWalk(t, seed)
			w.run()
			reads, acks = reads+min(w.reads, 1), acks+min(w.acks, 1)
			displacedReports += min(w.displacedReports, 1)
			turnEnds, turnStarts = turnEnds+min(w.turnEnds, 1), turnStarts+min(w.turnStarts, 1)
			held, suspended = held+min(w.held, 1), suspended+min(w.suspended, 1)
			earlierReads, earlierSentAgain = earlierReads+min(w.earlierReads, 1), earlierSentAgain+min(w.earlierSentAgain, 1)
			sweeps += min(w.sweeps, 1)
			for kind, n := range w.liveEnds {
				liveEnds[kind] += min(n, 1)
			}
			for at, n := range w.sweepsAt {
				sweepsAt[at] += n
			}
			for kind, n := range w.resultsTaken {
				results[kind] += min(n, 1)
			}
			resultsAfterVerdict += min(w.resultsAfterVerdict, 1)
			resultsAfterRead += min(w.resultsAfterRead, 1)
		})
	}
	t.Logf("seeds that walk a running read: %d; a late acknowledgement over a gone process: %d; a report read neither way over displaced's record: %d; an idle turn end: %d; a turn start after a running verdict: %d; a suspension held for a turn: %d; an operator's suspension landing: %d; after a running verdict, a displacement: %d, a death: %d, an end from outside the pod: %d; a running verdict over an earlier launch's end still untold: %d; the task sent again behind that end's words: %d; the sweep's report of the process running: %d",
		reads, acks, displacedReports, turnEnds, turnStarts, held, suspended, liveEnds[0], liveEnds[1], liveEnds[2], earlierReads, earlierSentAgain, sweeps)
	t.Logf("sweep reports of the process running while a death's relaunch waits in the pacing: %d; while any launch waits: %d; ready or idle: %d; in a turn: %d; after a restart: %d",
		sweepsAt[0], sweepsAt[1], sweepsAt[2], sweepsAt[3], sweepsAt[4])
	t.Logf("seeds that walk a prompt's result that ran no turn to its end, a provider error: %d, not invoked: %d; either after a running verdict, a read's or a sweep's, found the process running over a death: %d, after a read's: %d",
		results[0], results[1], resultsAfterVerdict, resultsAfterRead)
	if !t.Failed() && (reads == 0 || acks == 0 || displacedReports == 0 || turnEnds == 0 || turnStarts == 0 || held == 0 ||
		suspended == 0 || slices.Contains(liveEnds[:], 0) || earlierReads == 0 || earlierSentAgain == 0 || sweeps == 0 ||
		slices.Contains(sweepsAt[:], 0) || slices.Contains(results[:], 0) || resultsAfterVerdict == 0) {
		t.Fatal("a seed list that walks none of one of the orders, want each walked")
	}
}

type outsideWalk struct {
	t                                                  *testing.T
	seed                                               uint64
	rng                                                *rand.Rand
	more                                               *rand.Rand
	extra                                              *rand.Rand
	kinds                                              *rand.Rand
	h                                                  *harness
	ended                                              runtime.Locator
	generation                                         uint64
	task                                               string
	owing                                              bool
	sent                                               int
	walked                                             []string
	fault                                              string
	replayOwed                                         bool
	replayRead                                         uint64
	lost                                               bool
	restarted                                          bool
	diedFirst                                          bool
	displacedFirst                                     bool
	death                                              bool
	relaunchedDeath                                    bool
	continued                                          int
	displacement                                       bool
	relaunchedDisplacement                             bool
	outside                                            bool
	judged                                             int
	reads, acks, displacedReports                      int
	alive, podEnded                                    bool
	turnEnds, turnStarts, held, suspended, suspensions int
	liveEnds                                           [3]int
	life                                               *rand.Rand
	ending                                             bool
	cutAts                                             map[int64]bool
	judgedCause                                        string
	readEnded, judgedAfterRead                         bool
	cutSince                                           bool
	quietPrompts, quietFailures                        int
	closing                                            bool
	dying                                              int
	path                                               int
	details                                            int
	takenBack, sentAgain                               string
	seen                                               int
	earlierCause                                       string
	earlierTold                                        bool
	base                                               Budgets
	earlierReads                                       int
	earlierSentAgain                                   int
	turnEnd                                            turnEndWatch
	sweep                                              *rand.Rand
	sweeps                                             int
	sweepsAt                                           [5]int
	outlivedDeaths                                     int
	outlived                                           []string
	endedBy                                            string
	results                                            *rand.Rand
	answered                                           string
	resultsTaken                                       [2]int
	resultsAfterVerdict, resultsAfterRead              int
}

func newOutsideWalk(t *testing.T, seed uint64) *outsideWalk {
	w := &outsideWalk{t: t, seed: seed, rng: rand.New(rand.NewPCG(seed, 0)), more: rand.New(rand.NewPCG(seed, 1)),
		extra: rand.New(rand.NewPCG(seed, 3)), kinds: rand.New(rand.NewPCG(seed, 4)), life: rand.New(rand.NewPCG(seed, 6)),
		sweep: rand.New(rand.NewPCG(seed, 8)), results: rand.New(rand.NewPCG(seed, 9)), h: pacedHarness(t, wakeRate), judged: 1,
		cutAts: map[int64]bool{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("seed %d walked: %s", seed, strings.Join(w.walked, "; "))
		}
	})
	return w
}

func (w *outsideWalk) fail(format string, args ...any) {
	w.t.Helper()
	w.t.Fatalf("seed %d, after %s: %s", w.seed, strings.Join(w.walked, "; "), fmt.Sprintf(format, args...))
}

func (w *outsideWalk) run() {
	h := w.h
	w.diedFirst = w.more.IntN(3) == 0
	w.displacedFirst = !w.diedFirst && rand.New(rand.NewPCG(w.seed, 2)).IntN(4) == 0
	nothing, inTurn := w.more.IntN(4) == 0, w.rng.IntN(2) == 0
	idle := !nothing && rand.New(rand.NewPCG(w.seed, 5)).IntN(5) == 0
	stand := rand.New(rand.NewPCG(w.seed, 7))
	earlier := !nothing && stand.IntN(5) == 0
	switch {
	case nothing:
		h.reach(StateReady)
		w.walked = append(w.walked, "stood ready holding nothing")
	case earlier:
		w.standEarlier(stand.IntN(2) == 0)
	case idle:
		h.reach(StateIdle)
		w.walked = append(w.walked, "stood idle after a turn that ran its task to its end")
	case inTurn:
		h.reach(StateWorking)
		w.task = owedTask
		w.walked = append(w.walked, "stood in a turn of its confirmed task")
	default:
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: owedTask})
		w.task, w.owing = owedTask, true
		w.walked = append(w.walked, "stood ready holding its task sent and not confirmed")
	}
	queueAhead(h, 1)
	w.ended, w.generation, w.sent = h.locator(), h.generation(), len(h.prompts())
	w.quietPrompts = w.sent
	second := func() { w.step("a second passed", func() error { h.advance(time.Second); return nil }) }
	switch {
	case w.displacedFirst:
		w.setFaultTo(faultRelaunchRefused)
	case w.rng.IntN(2) == 0:
		w.setFault()
	}
	switch {
	case w.diedFirst:
		w.report("the end, read neither way", runtime.NotRecordedProcess, "")
		second()
	case w.displacedFirst:
		w.observe("the end, the daemon's replacement of the pod", runtime.Observation{Kind: runtime.Gone, Displaced: true})
		second()
	default:
		w.report("the end, read as outside", runtime.Gone, runtime.PodEndNotOurs)
	}
	for range w.rng.IntN(outsideSteps + 1) {
		w.beside()
		steps := []func(){
			func() { w.report("a report read as outside", runtime.Gone, runtime.PodEndNotOurs) },
			func() { w.report("a report read neither way", runtime.NotRecordedProcess, "") },
			func() { w.report("an Uncertain report", runtime.Uncertain, "") },
			w.setFault,
			w.clearFaults,
			second,
			w.restart,
		}
		if w.replayOwed {
			steps = append(steps, w.replay)
		}
		if w.alive {
			steps = append(steps, w.displace)
		}
		steps[w.rng.IntN(len(steps))]()
	}
	w.clearFaults()
	if w.replayOwed {
		w.replay()
	}
	w.report("a report read neither way", runtime.NotRecordedProcess, "")
	w.relaunch()
}

func (w *outsideWalk) standEarlier(own bool) {
	h := w.h
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: owedTask})
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "the pod's roles container was OOMKilled", Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
	w.earlierCause = h.claim().EndedWork.Cause
	if h.m.View().WakeWaiting != nil {
		h.advanceToTurn(h.m)
	}
	sent := len(h.prompts())
	h.relaunched()
	ready := h.wantPrompts(sent + 1)[sent]
	stood := "in its task's own turn, its prompt's result still to come"
	if !own {
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: ready.DeliveryID, AgentInvoked: false, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		stood = "in a turn its agent was in when its task came"
	}
	h.must(StreamTurnStart{Claim: h.token})
	w.task, w.base = owedTask, h.claim().Budgets
	w.walked = append(w.walked, "stood relaunched over an earlier death still untold, "+stood)
}

func (w *outsideWalk) step(name string, run func() error) {
	w.t.Helper()
	pre := w.h.claim()
	if err := run(); err != nil {
		name += " (answered: " + err.Error() + ")"
	}
	post := w.h.claim()
	before, after := pre.EndedWork, post.EndedWork
	if after.Cause != "" && after.Generation == w.generation {
		cut := w.ending && pre.Generation == w.generation && pre.Locator != nil &&
			(pre.State == StateWorking || pre.Pending != nil && !pre.Pending.ConfirmedAt.IsZero())
		joined := !after.At.Equal(before.At) && before.Tells() && (before.Turn || before.TaskTurn) &&
			w.cutAts[before.At.UnixNano()]
		if cut || joined {
			w.cutAts[after.At.UnixNano()] = true
		}
		w.cutSince = w.cutSince || cut
	}
	if p, q := pre.Pending, post.Pending; p != nil && q != nil && p.ID == q.ID && !p.ConfirmedAt.IsZero() && q.ConfirmedAt.IsZero() {
		w.takenBack = q.ID
	}
	w.ending = false
	w.walked = append(w.walked, name)
	w.check()
}

func (w *outsideWalk) report(name string, kind runtime.ObservationKind, reading runtime.PodEndReading) {
	w.observe(name, runtime.Observation{Kind: kind, EndReading: reading})
}

func (w *outsideWalk) observe(name string, observation runtime.Observation) {
	h := w.h
	c := h.claim()
	if observation.Kind == runtime.NotRecordedProcess && c.Generation == w.generation && c.recordedDisplaced() {
		w.displacedReports++
	}
	if gone := observation.Kind == runtime.Gone || observation.Kind == runtime.NotRecordedProcess; gone {
		if !observation.Displaced && observation.EndReading == "" {
			w.details++
			observation.Detail = fmt.Sprintf("report %d", w.details)
		}
		judged := c.Generation == w.generation && c.Locator != nil && slices.Contains(LiveStates(), c.State) &&
			h.m.View().WakeWaiting == nil
		if judged && w.judgedCause == "" {
			w.judgedCause, w.judgedAfterRead = firstJudgement(c, observation), w.readEnded
		}
		w.ending, w.alive = true, false
		w.podEnded = w.podEnded || observation.Displaced || observation.EndReading == runtime.PodEndNotOurs
	}
	observation.Locator, observation.At = w.ended, h.clock.Now()
	w.step(name, func() error { return h.handle(RuntimeObservation{Observation: observation}) })
}

func (w *outsideWalk) beside() {
	c := w.h.claim()
	ours := c.Generation == w.generation && c.Locator != nil
	writes := w.fault == "" || w.fault == faultRelaunchRefused
	if ours && w.diedFirst && !w.podEnded && writes && slices.Contains(LiveStates(), c.State) &&
		(w.outlivedDeaths == 0 || !c.DeathCharged && !c.judgedDeath()) && w.sweep.IntN(2) == 0 {
		w.sweepRunning()
	}
	if c = w.h.claim(); ours && w.reads == 0 && w.diedFirst && !w.podEnded && w.h.m.View().WakeWaiting == nil && writes &&
		w.extra.IntN(2) == 0 && w.outlivedDeaths == 0 {
		w.readRunning()
	}
	if c = w.h.claim(); ours && w.owing && !w.restarted && c.Pending != nil && c.Pending.ConfirmedAt.IsZero() &&
		w.extra.IntN(3) == 0 {
		w.lateAck()
	}
	if c = w.h.claim(); c.Generation == w.generation && c.Locator != nil &&
		c.State == StateWorking && c.Pending != nil && !c.Pending.ConfirmedAt.IsZero() && c.Pending.ID != w.answered &&
		w.results.IntN(2) == 0 {
		w.promptResult()
	}
	if c = w.h.claim(); w.alive && c.Generation == w.generation && c.Locator != nil {
		w.live()
	}
	if c = w.h.claim(); w.alive && c.Generation == w.generation && c.State == StateWorking && w.kinds.IntN(2) == 0 {
		w.idleTurnEnd()
	}
	if c = w.h.claim(); w.suspensions == 0 && c.Generation == w.generation && slices.Contains(LiveStates(), c.State) &&
		w.kinds.IntN(8) == 0 {
		w.suspend()
	}
}

func (w *outsideWalk) live() {
	if w.path == 0 {
		w.path = 1 + w.life.IntN(2)
	}
	for range 6 {
		c := w.h.claim()
		if !w.alive || c.Generation != w.generation || c.Locator == nil {
			return
		}
		switch {
		case c.State == StateWorking && (w.path == 2 || w.turnStarts == 0 || w.held > 0):
			w.idleTurnEnd()
		case w.path == 1 && c.State != StateWorking && w.turnStarts == 0 && c.Pending != nil &&
			c.Pending.ConfirmedAt.IsZero() && slices.Contains(w.h.outstanding(), c.Pending.ID):
			w.turnStart()
		case w.path == 1 && c.State == StateWorking && w.suspensions == 0:
			w.suspend()
		case w.path == 2 && c.State != StateWorking && w.life.IntN(2) == 0:
			w.liveEnd()
		default:
			return
		}
	}
}

func (w *outsideWalk) turnStart() {
	w.turnStarts++
	w.step("a turn start of the task sent again", func() error {
		return w.h.handle(StreamTurnStart{Claim: w.h.token})
	})
}

func (w *outsideWalk) promptResult() {
	h := w.h
	id, invoked := h.claim().Pending.ID, w.results.IntN(2) == 0
	result := StreamPromptResult{Claim: h.token, DeliveryID: id}
	name, kind := "a result of the task's prompt, not invoked", 1
	if invoked {
		result.AgentInvoked, result.Error, result.HTTPStatus = true, "overloaded_error", 529
		name, kind = "a result of the task's prompt, a provider error", 0
	}
	w.answered = id
	w.resultsTaken[kind]++
	if w.alive && w.endedBy != "" {
		w.resultsAfterVerdict++
		if w.endedBy == "the read" {
			w.resultsAfterRead++
		}
	}
	takenBack, again := w.takenBack, id == w.sentAgain
	w.step(name, func() error {
		err := h.handle(result)
		if again {
			w.sentAgain = h.claim().EndedWork.SentAgain
		}
		return err
	})
	w.takenBack = takenBack
}

func (w *outsideWalk) liveEnd() {
	switch w.life.IntN(3) {
	case 0:
		w.displace()
	case 1:
		w.liveEnds[1]++
		w.observe("a death of the process a running verdict found running", runtime.Observation{Kind: runtime.Gone})
	default:
		w.liveEnds[2]++
		w.observe("an end from outside the pod of the process a running verdict found running",
			runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs})
	}
}

func (w *outsideWalk) displace() {
	w.liveEnds[0]++
	w.observe("the daemon's replacement of the pod of the process a running verdict found running",
		runtime.Observation{Kind: runtime.Gone, Displaced: true})
}

func (w *outsideWalk) idleTurnEnd() {
	w.turnEnds++
	w.step("an idle turn end, its activity report saying nothing runs", func() error {
		h := w.h
		before := h.claim().Pending
		h.reportActivity()
		err := h.handle(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; before != nil && !before.ConfirmedAt.IsZero() && (p == nil || p.Task != w.task) {
			w.task = ""
		}
		return err
	})
}

func (w *outsideWalk) suspend() {
	w.suspensions++
	w.ending = true
	w.step("an operator's suspension", func() error {
		h := w.h
		err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
		switch {
		case errors.Is(err, ErrSuspendHeld):
			w.held++
			w.ending = false
			return nil
		case h.claim().State == StateSuspended:
			w.suspended++
			w.alive = false
		}
		return err
	})
}

func (w *outsideWalk) readRunning() {
	w.reads++
	if w.earlierCause != "" && !w.earlierTold {
		w.earlierReads++
	}
	w.step("a read at a caller's request, finding the process running", func() error {
		h := w.h
		pre := h.claim()
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
		if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
			w.fail("the read answered %q, want %q", got, ProcessRuns)
		}
		w.outlive(pre, "the read")
		return nil
	})
}

func (w *outsideWalk) outlive(pre Claim, verdict string) {
	h := w.h
	if c, stored := h.claim(), h.store.load(h.token); c.judgedDeath() || stored.judgedDeath() {
		w.fail("the claim reads a judged death %v (%v stored) after %s found the process running, want it over",
			c.judgedDeath(), stored.judgedDeath(), verdict)
	}
	if pre.DeathCharged || pre.judgedDeath() {
		w.judged++
		w.outlivedDeaths, w.endedBy = w.outlivedDeaths+1, verdict
		if e := pre.EndedWork; e.Died && e.Generation == w.generation {
			w.outlived = append(w.outlived, e.Cause)
		}
	}
	w.death, w.turnEnd, w.cutAts, w.cutSince = false, turnEndWatch{}, map[int64]bool{}, false
	w.alive, w.judgedCause, w.judgedAfterRead, w.sentAgain = true, "", false, ""
	w.readEnded = pre.EndedWork.Died && pre.EndedWork.Generation == w.generation &&
		h.claim().EndedWork.Generation == w.generation
	if p := pre.Pending; p != nil && p.ID == w.takenBack {
		w.sentAgain = p.ID
	}
}

func (w *outsideWalk) sweepRunning() {
	h := w.h
	pre, waiting := h.claim(), h.m.View().WakeWaiting != nil
	w.sweeps++
	for at, landed := range []bool{waiting && pre.chargedDeath(), waiting, pre.State != StateWorking,
		pre.State == StateWorking, w.restarted} {
		if landed {
			w.sweepsAt[at]++
		}
	}
	ends := pre.DeathCharged || pre.judgedDeath()
	if ends && w.earlierCause != "" && !w.earlierTold {
		w.earlierReads++
	}
	w.step("the sweep's report of the process, finding it running", func() error {
		h.conn.SetStreaming(pre.State == StateWorking)
		err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: w.ended, Kind: runtime.Alive, At: h.clock.Now()}})
		h.conn.SetStreaming(false)
		if ends {
			w.outlive(pre, "the sweep")
		}
		w.alive = true
		return err
	})
}

func (w *outsideWalk) lateAck() {
	w.acks++
	w.step("a late acknowledgement of the task's prompt", func() error {
		h := w.h
		return h.handle(PromptAcked{Claim: h.token, Generation: w.generation, DeliveryID: h.claim().Pending.ID})
	})
}

func (w *outsideWalk) setFault() {
	faults := []string{faultTakeBackRefused, faultClaimRefused, faultUnknownLanded, faultUnknownLost}
	fault := faults[w.rng.IntN(len(faults))]
	if w.more.IntN(len(faults)+1) == 0 {
		fault = faultRelaunchRefused
	}
	w.setFaultTo(fault)
}

func (w *outsideWalk) setFaultTo(fault string) {
	w.step("a fault set: "+fault, func() error {
		w.fault = fault
		w.applyFault()
		return nil
	})
}

func (w *outsideWalk) clearFaults() {
	w.step("the faults cleared", func() error {
		w.fault = ""
		w.applyFault()
		return nil
	})
}

func (w *outsideWalk) applyFault() {
	h := w.h
	answerEveryWrite(h)
	switch w.fault {
	case faultTakeBackRefused:
		h.store.fail("PutDelivery", errStoreRefused)
	case faultClaimRefused:
		h.store.fail("PutClaim", errStoreRefused)
	case faultUnknownLanded, faultUnknownLost:
		h.m.deps.Store = &unknownOutcomeStore{memStore: h.store, landed: w.fault == faultUnknownLanded}
	case faultRelaunchRefused:
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	}
}

func (w *outsideWalk) restart() {
	w.step("a restart", func() error {
		h := w.h
		h.restart()
		firstAhead(h.deps.WakePace.Pacer, 1)
		w.applyFault()
		stored := h.store.load(h.token)
		if e := stored.EndedWork; !e.FromOutside && !e.Displaced || e.Generation != w.generation {
			w.lost = true
		}
		w.restarted = true
		w.turnEnd.restarted(h)
		w.death, w.displacement = false, false
		w.judgedCause = storedJudgement(stored, w.generation)
		w.judgedAfterRead = w.judgedAfterRead && w.judgedCause != ""
		w.replayOwed = stored.DeathCharged && stored.Locator != nil && slices.Contains(LiveStates(), stored.State)
		w.replayRead = stored.Generation
		return nil
	})
}

func (w *outsideWalk) replay() {
	w.replayOwed = false
	w.step("the boot's replay", func() error {
		return w.h.handle(RecordedDeath{Claim: w.h.token, Generation: w.replayRead})
	})
}

func (w *outsideWalk) relaunch() {
	h := w.h
	if c := h.claim(); c.Generation == w.generation && c.State != StateSuspended {
		if waiting := h.m.View().WakeWaiting; waiting == nil || waiting.Kind != WakeLaunch {
			w.fail("the claim waits for %+v, want its relaunch waiting its turn", waiting)
		}
		w.ending = true
		w.step("the relaunch's turn", func() error { h.advanceToTurn(h.m); return nil })
	}
	if h.claim().State == StateSuspended {
		w.step("the operator's resume", func() error {
			return h.handle(RequestResume{Claim: h.token, By: SuspendedByOperator})
		})
		if h.m.View().WakeWaiting != nil {
			w.step("the resumed launch's turn", func() error { h.advanceToTurn(h.m); return nil })
		}
	}
	w.closing = true
	before := len(h.prompts())
	w.step("the relaunch's ready", func() error {
		h.relaunched()
		return nil
	})
	prompts := h.prompts()[before:]
	switch {
	case w.task == "" && (len(prompts) > 1 || len(prompts) == 1 && !strings.Contains(prompts[0].Message, "ended because")):
		w.fail("the relaunched role was sent %+v, want nothing but the daemon's own delivery of a record that tells: it held no task", prompts)
	case w.task != "" && (len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, w.task)):
		w.fail("the relaunched role was sent %+v, want its task %q once", prompts, w.task)
	}
	for _, p := range prompts {
		if w.relaunchedDeath && strings.Contains(p.Message, endFromOutside) {
			w.fail("the relaunched role was sent %q, want a death died judged never told as an end from outside the pod", p.Message)
		}
		if (w.relaunchedDisplacement || w.outside) && strings.Contains(p.Message, diedWords) {
			w.fail("the relaunched role was sent %q, want a displacement or an end decided from outside the pod never told as a death", p.Message)
		}
		if !w.cutSince && strings.Contains(p.Message, "interrupted") {
			w.fail("the relaunched role was sent %q, want no turn told interrupted where no end cut one off since the last running verdict, a read's or a sweep's", p.Message)
		}
	}
}
