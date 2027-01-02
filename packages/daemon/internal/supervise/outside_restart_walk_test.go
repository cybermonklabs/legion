package supervise

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	outsideSeeds = 1000
	outsideSteps = 10
)

const (
	faultUndecided       = "the read between a death's record and its charge refused"
	faultClaimRefused    = "the claim's PutClaim refused"
	faultUnknownLanded   = "writes of unknown outcome, landed"
	faultUnknownLost     = "writes of unknown outcome, not landed"
	faultRelaunchRefused = "the relaunch refused by the lifecycle recheck"
)

func TestAnEndFromOutsideHoldsItsInvariantsInRandomOrders(t *testing.T) {
	t.Parallel()
	var reads, displacedReports, turnEnds, turnStarts, held, suspended, earlierReads, sweeps, undecided int
	var liveEnds [3]int
	var sweepsAt [5]int
	for seed := uint64(1); seed <= outsideSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			w := newOutsideWalk(t, seed)
			w.run()
			reads, undecided = reads+min(w.reads, 1), undecided+min(w.undecided, 1)
			displacedReports += min(w.displacedReports, 1)
			turnEnds, turnStarts = turnEnds+min(w.turnEnds, 1), turnStarts+min(w.turnStarts, 1)
			held, suspended = held+min(w.held, 1), suspended+min(w.suspended, 1)
			earlierReads += min(w.earlierReads, 1)
			sweeps += min(w.sweeps, 1)
			for kind, n := range w.liveEnds {
				liveEnds[kind] += min(n, 1)
			}
			for at, n := range w.sweepsAt {
				sweepsAt[at] += n
			}
		})
	}
	t.Logf("seeds that walk a running read: %d; a death judged and not decided: %d; a report read neither way over displaced's record: %d; an idle turn end: %d; a turn start after a running verdict: %d; a suspension held for a turn: %d; a daemon suspension landing: %d; after a running verdict, a displacement: %d, a death: %d, an end from outside the pod: %d; a running verdict over an earlier launch's end still untold: %d; the sweep's report of the process running: %d",
		reads, undecided, displacedReports, turnEnds, turnStarts, held, suspended, liveEnds[0], liveEnds[1], liveEnds[2], earlierReads, sweeps)
	t.Logf("sweep reports of the process running while a death's relaunch waits in the pacing: %d; while any launch waits: %d; ready or idle: %d; in a turn: %d; after a restart: %d",
		sweepsAt[0], sweepsAt[1], sweepsAt[2], sweepsAt[3], sweepsAt[4])
	if !t.Failed() && (reads == 0 || undecided == 0 || displacedReports == 0 || turnEnds == 0 || turnStarts == 0 || held == 0 ||
		suspended == 0 || slices.Contains(liveEnds[:], 0) || earlierReads == 0 || sweeps == 0 || slices.Contains(sweepsAt[:], 0)) {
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
	agentRun                                           bool
	reads, undecided, displacedReports                 int
	alive, podEnded                                    bool
	turnEnds, turnStarts, held, suspended, suspensions int
	liveEnds                                           [3]int
	life                                               *rand.Rand
	ending                                             bool
	cutAts                                             map[int64]bool
	judgedCause                                        string
	readEnded, judgedAfterRead                         bool
	cutSince                                           bool
	closing                                            bool
	dying                                              int
	path                                               int
	details                                            int
	earlierCause                                       string
	earlierTold                                        bool
	base                                               Budgets
	earlierReads                                       int
	turnEnd                                            turnEndWatch
	sweep                                              *rand.Rand
	sweeps                                             int
	sweepsAt                                           [5]int
	outlivedDeaths                                     int
	outlived                                           []string
	endedBy                                            string
}

func newOutsideWalk(t *testing.T, seed uint64) *outsideWalk {
	w := &outsideWalk{t: t, seed: seed, rng: rand.New(rand.NewPCG(seed, 0)), more: rand.New(rand.NewPCG(seed, 1)),
		extra: rand.New(rand.NewPCG(seed, 3)), kinds: rand.New(rand.NewPCG(seed, 4)), life: rand.New(rand.NewPCG(seed, 6)),
		sweep: rand.New(rand.NewPCG(seed, 8)), h: pacedHarness(t, wakeRate), agentRun: seed%2 == 0, judged: 1,
		cutAts: map[int64]bool{}}
	if w.agentRun {
		w.h.deps.AgentRun = func(claim.Token, uint64) bool { return true }
		w.h.m.deps.AgentRun = w.h.deps.AgentRun
	}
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
	case earlier:
		w.standEarlier()
	case idle:
		h.reach(StateIdle)
		w.walked = append(w.walked, "stood idle after a turn that ended")
	case !nothing && inTurn:
		h.reach(StateWorking)
		w.walked = append(w.walked, "stood in a turn")
	default:
		h.reach(StateReady)
		w.walked = append(w.walked, "stood ready")
	}
	queueAhead(h, 1)
	w.ended, w.generation = h.locator(), h.generation()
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

func (w *outsideWalk) standEarlier() {
	h := w.h
	h.reach(StateReady)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "the pod's roles container was OOMKilled", Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
	w.earlierCause = h.claim().EndedWork.Cause
	if h.m.View().WakeWaiting != nil {
		h.advanceToTurn(h.m)
	}
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	w.earlierTold, w.base = w.agentRun, h.claim().Budgets
	if e := h.claim().EndedWork; e.Cause != w.earlierCause || e.Tells() == w.agentRun {
		w.t.Fatalf("the relaunched claim records %+v, want the earlier death's, told by the agent's runner: %t", e, w.agentRun)
	}
	w.walked = append(w.walked, fmt.Sprintf("stood in a turn of the launch after an earlier death, told %t", w.earlierTold))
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
			pre.State == StateWorking
		joined := !after.At.Equal(before.At) && before.Tells() && before.Turn &&
			w.cutAts[before.At.UnixNano()]
		if cut || joined {
			w.cutAts[after.At.UnixNano()] = true
		}
		w.cutSince = w.cutSince || cut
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
	w.step(name, func() error {
		err := h.handle(RuntimeObservation{Observation: observation})
		if c := h.claim(); c.Generation == w.generation && !c.DeathCharged && c.judgedDeath() {
			w.undecided++
		}
		return err
	})
}

func (w *outsideWalk) beside() {
	c := w.h.claim()
	ours := c.Generation == w.generation && c.Locator != nil
	writes := w.fault == "" || w.fault == faultRelaunchRefused || w.fault == faultUndecided
	if ours && w.diedFirst && !w.podEnded && writes && slices.Contains(LiveStates(), c.State) &&
		(w.outlivedDeaths == 0 || !c.DeathCharged && !c.judgedDeath()) && w.sweep.IntN(2) == 0 {
		w.sweepRunning()
	}
	if c = w.h.claim(); ours && w.reads == 0 && w.diedFirst && !w.podEnded && w.h.m.View().WakeWaiting == nil && writes &&
		w.extra.IntN(2) == 0 && w.outlivedDeaths == 0 {
		w.readRunning()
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
		case w.path == 1 && c.State != StateWorking && w.turnStarts == 0:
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
	w.step("a turn start", func() error {
		return w.h.handle(StreamTurnStart{Claim: w.h.token})
	})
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
		w.h.reportActivity()
		return w.h.handle(StreamTurnEnd{Claim: w.h.token})
	})
}

func (w *outsideWalk) suspend() {
	w.suspensions++
	w.ending = true
	w.step("a daemon suspension", func() error {
		h := w.h
		err := h.handle(RequestEnd{Claim: h.token})
		switch {
		case errors.Is(err, ErrInTurn):
			w.held++
			w.ending = false
			return nil
		case h.claim().State == StateQueued:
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
	w.alive, w.judgedCause, w.judgedAfterRead = true, "", false
	w.readEnded = pre.EndedWork.Died && pre.EndedWork.Generation == w.generation &&
		h.claim().EndedWork.Generation == w.generation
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
		err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: w.ended, Kind: runtime.Alive, At: h.clock.Now()}})
		if ends {
			w.outlive(pre, "the sweep")
		}
		w.alive = true
		return err
	})
}

func (w *outsideWalk) setFault() {
	faults := []string{faultUndecided, faultClaimRefused, faultUnknownLanded, faultUnknownLost}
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
	case faultUndecided:
		h.m.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return false, errStoreRefused }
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
	if c := h.claim(); c.Generation == w.generation && c.State != StateQueued {
		if waiting := h.m.View().WakeWaiting; waiting == nil || waiting.Kind != WakeLaunch {
			w.fail("the claim waits for %+v, want its relaunch waiting its turn", waiting)
		}
		w.ending = true
		w.step("the relaunch's turn", func() error { h.advanceToTurn(h.m); return nil })
	}
	if h.claim().State == StateQueued {
		w.step("the operator's start", func() error {
			return h.handle(RequestSpawn{Claim: h.token, Exempt: true})
		})
		if h.m.View().WakeWaiting != nil {
			w.step("the resumed launch's turn", func() error { h.advanceToTurn(h.m); return nil })
		}
	}
	e := h.claim().EndedWork
	if e.Tells() {
		words := RelaunchSentence(e)
		if w.relaunchedDeath && strings.Contains(words, endFromOutside) {
			w.fail("the relaunched claim's record says %q, want a death died judged never told as an end from outside the pod", words)
		}
		if (w.relaunchedDisplacement || w.outside) && strings.Contains(words, diedWords) {
			w.fail("the relaunched claim's record says %q, want a displacement or an end decided from outside the pod never told as a death", words)
		}
		if !w.cutSince && strings.Contains(words, "interrupted") {
			w.fail("the relaunched claim's record says %q, want no turn told interrupted where no end cut one off since the last running verdict, a read's or a sweep's", words)
		}
	}
	w.closing = true
	w.step("the relaunch's ready", func() error {
		h.relaunched()
		return nil
	})
	if told := h.claim().EndedWork; told.Cause != e.Cause || told.Tells() != (e.Tells() && !w.agentRun) {
		w.fail("the relaunch's ready left the record %+v of %+v, want it told by the agent's runner alone", told, e)
	}
}
