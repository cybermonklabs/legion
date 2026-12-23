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

// An end from outside the pod holds its invariants in random orders of the events that can meet
// it, against the real machine and this file's harness, from a fixed list of seeds, so every run
// walks the same orders and a failing seed is replayed by its subtest's name. Each seed stands
// the claim in a turn of its confirmed task, ready holding its task sent and not confirmed, in
// about one seed of five of those idle after a turn that ran its task to its end, in about one of
// five relaunched over an earlier launch's death still untold, in a turn its agent was in when
// the task came or, as often, in the task's own turn (standEarlier), or, in about one seed of
// four, ready holding nothing, with no task and no turn, parks the relaunch behind another
// claim's wake, maybe sets a fault for the next writes, and sends the end: in about one seed of
// three a report read neither way, which died judges a death (diedFirst); in about one of the
// rest in four the daemon's own replacement of the pod, which displaced judges first
// (displacedFirst), its relaunch refused by the lifecycle recheck; a second after either; and
// otherwise a Gone report read as an end from outside the pod.
// Then come up to outsideSteps random steps, each one of a report read as outside, a report read
// neither way, an Uncertain report (a claim write), a fault set for the next writes (a write
// refused or of unknown outcome, or the relaunch refused by the lifecycle recheck), the faults
// cleared, a second passing, a daemon restart, the boot's replay a restart owes where its store
// held the decision (internal/daemon's recordedDeaths), and, while a running verdict, a read's or
// a sweep's, found the process running, the daemon's replacement of its pod. Each report read
// neither way carries a detail of its own, so each death's cause is its own. Before each step,
// drawn from streams of their own so the steps above stay the ones each seed walked before them,
// may come: the runtime's sweep reporting the process running (sweepRunning), as the reviewer's
// probe sent it, at any step of a walk whose first report was read neither way before any report
// read the pod ended, where the claim records the ended launch live and the store takes its
// writes, whatever waits or runs: a death's relaunch waiting in the pacing, any launch waiting,
// ready or idle, in a turn, after a restart; a read of the process at a caller's request that
// finds it running (ReadProcess), once in a walk, in such a walk, wherever no launch waits; either
// running verdict ends a death died judged once in a walk at most; on the daemon that read the
// end, where the claim stood holding its task sent and still holds it, a late acknowledgement of
// that task's prompt (acked), as the send in flight at the end gives one, or the shim's second
// answer for one prompt; Oh My Pi's result of the prompt of the task the claim is in a turn of,
// that turn having run nothing to its end, a provider error's or one not invoked (promptResult),
// at any step where the claim records the ended launch working in a turn of its pending task,
// confirmed, its pod read as ended or not (promptResult says why), after a restart too; the steps
// of a process a running verdict found running (live): the end of its turn with an activity
// report that says nothing runs, the turn start of the task sent again, a suspension held for that
// turn, and an end of the process; and, once in a walk, an operator's suspension, held for the
// turn where the claim is in one over a process the daemon does not hold gone (holdSuspension),
// and landing where it arrives otherwise. An event the machine answers with an error is allowed.
// The walk closes with the faults cleared, the replay still owed, one report read neither way, the
// relaunch's turn, the operator's resume where the claim is suspended, and the relaunch's ready.
//
// After every step, with the seed and the steps walked in each failure:
//
//  1. Where the end's first report was read as outside, or was the daemon's own replacement of
//     the pod, and no restart came while the store held no record of the ended launch typed as
//     an end from outside the pod or as displaced's, the claim is charged nothing, in memory or
//     in the store; otherwise, at most one death and its launch failure for each death judged,
//     and a running verdict ends a judged death (reportedProcess), so the end a later report
//     finds is judged afresh. What the earlier launch's death charged before the walk began is
//     no part of either (outsideWalk.base).
//  2. The claim and the store hold the task, where the claim held one, at every step: it is
//     never retired, but by the end of a turn that confirmed it in a process a running verdict
//     found running, which served it.
//  3. Once the claim reads the end decided (Claim.DeathCharged), the end of the turn
//     (Claim.LastTurnEnd) does not move in it, and once the stored claim reads it decided, not in
//     the store either (turnEndWatch). A decision D1 made in memory and its store refused is gone
//     at a restart, and D2 makes it again, so the claim's watch starts again where the restored
//     claim is undecided; the store's never does. A running verdict clears the decision, in the
//     claim and in the store, so both watches start again there.
//  4. At the relaunch's ready the task is sent once, never twice, and a claim that held nothing
//     is sent nothing but the daemon's own delivery of a record that tells (queueRelaunch); an
//     end the claim held decided from outside the pod is never told as a death
//     (outsideWalk.relaunch). The walk's claim holds no record of a launch before the ended one
//     but the earlier launch's death it stood over, so every other record it tells is one an end
//     of the ended launch made.
//  5. While the claim holds its end decided from outside the pod, a paced wake the machine holds
//     at a place waits in the pacing's second queue: such an end charges no death, so its
//     relaunch is never placed as a charged death's (outsideEndQueued). And once the claim holds
//     a death of the ended launch that died judged (judgedDeath), decided or recorded with its
//     take-back refused, that first judgement stands for as long as the claim holds that launch,
//     or until a running verdict, a read's or a sweep's, finds the process running: the claim
//     never reads as an end from outside the pod, a paced wake it holds waits in the first
//     queue, no step logs a line of an end continued uncharged (continuedFromOutsideLine), and
//     the relaunch tells the role nothing of an end from outside the pod (deathRetyped,
//     outsideWalk.deathStands, outsideWalk.relaunch).
//     Once the claim holds displaced's record of the ended launch (recordedDisplaced), that
//     first judgement stands for as long as the claim holds that launch: no report reaches died,
//     the claim never holds a death died judged, a paced wake it holds waits in the second queue,
//     and the relaunch tells the role nothing of a death (displacementRejudged,
//     outsideWalk.displacementStands, outsideWalk.relaunch). A restart whose store held neither
//     the record nor the decision forgets the judgement, and the claim it restores is judged
//     afresh. The claim reads a charged death only where died judged its process
//     (deathUnjudged): an end endedFromOutside decided, displaced's first judgement of it
//     included, reads as decided from outside the pod.
//  6. No prompt failure is charged for a process reported gone, and the turn-start timer
//     (TimerTurn) is never armed while the machine holds the process gone (Claim.ProcessGone). A
//     process a running verdict found running can let the wait for a turn of a prompt sent to it
//     run out, which charges a prompt failure as for any live process.
//  7. A record that tells a turn cut off (EndedWork.Turn, TaskTurn) is told only where an end cut
//     one off: it is a record an end of the process made — a report judged, a suspension landing,
//     the relaunch's turn — that came while the claim was in a turn or held its task confirmed, or
//     one joined over such a record while that record still told (outsideWalk.cutAts). A record
//     an end made over a turn that ended normally, or over a task a turn confirmed and ran to its
//     end, tells no turn cut off.
//  8. A record of the ended launch, told or not, holds the cause of the end that first judged that
//     launch: died's in that death's own words, displaced's or the end from outside the pod's, as
//     judge routes the first report it judges (firstJudgement), and the claim types it as that
//     judgement where displaced's or the end from outside the pod's judged first
//     (recordedDisplaced, recordedFromOutside). A running verdict ends that judgement, and a
//     restart whose store kept no judgement of the launch forgets it, so the next report judges
//     afresh (storedJudgement); a judgement over the record of a death a running verdict ended
//     leaves that record, where it is told by no delivery, holding no fact of that death — no
//     turn, task's turn, background work or report — as the same end that ended nothing worth
//     telling leaves its record with no death before it (retype, reportedProcess). An end that
//     ended nothing worth telling over the earlier launch's record still untold keeps that
//     record's words (leaveRecord), which are no cause of the ended launch.
//  9. No end is told to a process that has not ended. While a process a running verdict found
//     running lives — no report has found it gone, no suspension stopped it and no launch
//     replaced it — the claim holds no record of the ended launch that tells, in memory or in
//     the store, so no prompt, relaunch task or catch-up tells it an end of its own; no prompt to
//     it says that it ended, that a turn of it was cut off or that its pod ran out of memory
//     (tellsEnd); the task the death took back goes to it again behind the one sentence of a
//     task sent again (sentAgainTask), and no other prompt carries that sentence. A false death
//     erases nothing: where the claim stood over the earlier launch's death still untold, every
//     prompt to that process tells that end in its own words, until a turn confirms one that
//     told it, and tells no other, and the sentence of a task sent again follows that end's
//     words. The death a running verdict ended, a read's or a sweep's, never came, so it is
//     never told afterwards: no record that tells holds its cause, and no prompt, a relaunched
//     role's among them, says it (outsideWalk.outlived); and no launch replaces the live process
//     before a step has ended it, as the relaunch of that death would at its turn.
//
// The negative controls are the table test's: judge routing on decidedFromOutside fails
// invariant 1, a report read neither way over a record with no decision charged a death, on one
// daemon or after a restart that kept the record; endedFromOutside deciding again at every
// report fails invariant 3, D2's report before the replay over a stored decision moving the end
// of the turn after the decision; WakeQueue reading Claim.DeathCharged in place of
// Claim.chargedDeath fails invariant 5; judge sending every report read as outside to
// endedFromOutside whatever the claim holds, as it did before judgedDeath, fails invariant 5's
// second half, a report read as outside over a death died judged continued as an end from
// outside the pod and logging that end's line, or invariant 3 first, where that report over a
// decided death moves the end of the turn; markFromOutside leaving a standing record of the
// launch untyped fails invariant 5's last sentence, a report read as outside over displaced's
// record deciding a charged death that died never judged; judge sending a report read neither
// way over displaced's record to died fails invariant 1 or the displacement's sentence of
// invariant 5; displaced leaving no record of an end that ended nothing worth telling fails
// invariant 1 where the claim stood holding nothing or holding its task sent and not confirmed;
// reportedProcess leaving the record's death judgement standing fails the running read's own
// check, the claim and the store still holding the death after it; judge leaving TimerTurn armed
// on a gone verdict, or acked arming it over a gone process, fails invariant 6; recordEnd
// recording every end as one that cut off the task's turn, or recording the turn a claim idle
// after a normal turn end ran as cut off (EndedWork.Turn of an idle state, seed 2 among others),
// fails invariant 7; and markFromOutside letting a later report read as outside give every
// standing record of the launch its own cause fails invariant 8 (seed 7 among others).
//
// Over the record of a death a running verdict ended: reportedProcess keeping the take-back's
// mark (Machine.cutTurnOf) fails invariant 7 (37 seeds, 48, 638 and 976 among them), and keeping
// the death's turn on the record fails it too (23 seeds, 9 and 48 among them); markDisplaced
// leaving that record untyped fails invariant 8 (seeds 48, 271, 341, 457, 481, 504, 768), and so
// does died typing it without its own cause (14 seeds, 9, 48 and 204 among them), markFromOutside
// typing it so (seeds 74, 151, 206, 472, 754, 894); reportedProcess leaving it untold fails
// invariant 9 (63 seeds, 9 and 48 among them), and so does Delivery.message sending the task sent
// again with no sentence (41 seeds, 9 and 48 among them), and reportedProcess marking a record
// that joined the earlier launch's told whole rather than putting that one back (18 seeds, 115,
// 262 and 638 among them; at 638 and 906 the task the death took back goes again with no word of
// that launch's end). retype untelling that record, and reportedProcess keeping on it the
// background work and report the death read, are held by the rows of
// TestAnEndThatCutsOffNothingAfterARunningReadTellsWhatItWouldWithNoFalseDeath, which compare
// what the role is told with what the same end tells with no false death. judge leaving a death's
// relaunch waiting when the sweep finds the process running, as it did before it dropped that
// relaunch (dropOutlivedRelaunch), fails invariant 9 at the relaunch's turn, which records that
// death again and tells it (seeds 247, 306, 403, 483, 687, 767), or invariant 6 first, a report
// the waiting launch drops leaving the turn-start timer armed over the process it found gone
// (seeds 125, 130, 359, 372, 544, 917).
// The walk holds no project pause, so judge dropping only a relaunch the pacing holds walks here
// as the fix does; the rows of a relaunch the pause's gate holds catch it (relaunch_waits_test.go).
//
// The test fails unless some seed walks each of the orders the walk was given for them: the
// running read, the late acknowledgement over a gone process, a report read neither way over
// displaced's record, an idle turn end, a turn start of the task sent again after a running
// verdict, a suspension held for a turn, an operator's suspension that lands where it arrives,
// after a running verdict, a displacement, a death and an end from outside the pod, a running
// verdict over the earlier launch's death still untold, the task sent again behind that death's
// words, the sweep's report of the process running, a prompt's result of each kind that ran no
// turn to its end, and such a result after a running verdict ended a death, and unless some
// sweep report lands while a death's relaunch waits in the pacing, while any launch waits, ready
// or idle, in a turn and after a restart; it logs how many seeds walk each, how many of them
// walk such a result after a read's verdict alone, and how many sweep reports land at each of
// those points.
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
