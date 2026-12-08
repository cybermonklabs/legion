package supervise

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A push row (Number == 0) stays on main's push path for its whole life, on a claim whose plugin
// takes tasks too, so each test here drives one of main's rules over such a row and holds the
// claim to main's outcome. The take model keeps only the claim's turn count and connection view
// across the row (keepsTakeBookkeeping); each other rule it changes is gated on onTakePath, which
// is false for a push row.

// A turn that starts and ends while the claim's session is being compacted ends on the compaction
// in memory alone (turnEnded), and its end reaches the store with the compaction's end
// (compactionOver), as main's does. The claim is restored ready on a plugin that takes tasks,
// holding a push row the first hello leaves unsent, and the compaction is taken over it. The store
// still reads the turn open after its end, and reads it closed once the compaction ends.
//
// The negative control is turnEnded writing that end for every claim the take model keeps
// (endTurnUnderCompaction given keepsTakeBookkeeping, which takeClaim makes true for this push
// row): the store reads the turn closed before the compaction ends.
func TestATurnEndUnderACompactionOverAPushRowOnATakeClaimWaitsForTheCompactionsEnd(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	wantPushRowOnATakeClaim(h)
	h.must(StreamTurnStart{Claim: h.token})
	if _, open := h.store.load(h.token).OpenTurn(); !open {
		t.Fatal("fixture: the store does not read the turn started under the compaction as open")
	}
	h.advance(time.Second)

	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	h.wantState(StateWorking)
	if _, open := h.claim().OpenTurn(); open {
		t.Error("memory reads the turn open after its end")
	}
	if _, open := h.store.load(h.token).OpenTurn(); !open {
		t.Error("the store reads the turn closed before the compaction's end; want its end in memory alone until then")
	}

	finish(nil)

	h.wantState(StateIdle)
	if stored := h.store.load(h.token); stored.State != StateIdle {
		t.Errorf("the stored claim is %s after the compaction's end, want idle", stored.State)
	} else if _, open := stored.OpenTurn(); open {
		t.Error("the store reads the turn open after the compaction's end; want its end written with the give-back")
	}
}

// A compaction's end leaves standing the question a restart left (askFirst) over the claim's push
// row (compactionOver), as main's does, so the next turn that names no prompt is taken for the
// row's turn and confirms it on that question (turnAnswers, confirmByQuestion). The claim is
// restored ready on a plugin that takes tasks, holding an unconfirmed push row the first hello
// leaves unsent, so the question stands when the compaction is taken over it. The compaction ends,
// and a turn starts.
//
// The negative control is compactionOver clearing the question for every claim the take model
// keeps (keepsTakeBookkeeping, which takeClaim makes true for this push row): the turn confirms
// nothing.
func TestACompactionsEndOverAPushRowOnATakeClaimLeavesTheRestartsQuestionToTheNextTurn(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	wantPushRowOnATakeClaim(h)
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("fixture: the push row %+v is confirmed before the compaction ends, want it owed", p)
	}
	finish(nil)
	h.wantState(StateReady)

	h.must(StreamTurnStart{Claim: h.token})

	h.wantState(StateWorking)
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if p := c.Pending; p == nil || p.Number != 0 || p.ConfirmedAt.IsZero() {
			t.Errorf("after the turn's start the claim holds delivery %q, number %d, confirmed %t; want the push row confirmed on the restart's question",
				pendingID(p), pendingNumber(p), p != nil && !p.ConfirmedAt.IsZero())
		}
	}
}

// A push row on a take claim keeps main's turn-start rule while a report of an earlier take
// awaits its start frame (reportedAhead): a start over the working claim clears the restart's
// question (askFirst), so the next sweep leaves the claim working for that turn. The claim is
// restored working over an accepted take whose turn has not started, and its hello's ask gets no
// answer. The take's report arrives before its start, then registrations below and at the take
// contract leave a push row queued between them. With no plugin source, both registrations stand.
//
// The negative control is turnStartedWhileBusy reading reportedAhead without onTakePath: the
// push row takes the take-start branch, keeps askFirst, and the sweep ends the turn.
func TestAStartOverAPushRowOnATakeClaimClearsTheRestartsQuestionDespiteAnEarlierTakesReport(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	c := reconnectFixture(StateWorking)
	c.Pending.TurnStarted = false
	h.restore(c)
	h.helloOf(true, false)
	h.mustReport(nil)
	queuePushRowAcrossATakeContractChange(h)
	h.wantState(StateWorking)

	h.must(StreamTurnStart{Claim: h.token})
	h.observe(runtime.Alive)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if c.State != StateWorking {
			t.Errorf("after the sweep the claim is %s; want working after the push row's start answered the restart's question", c.State)
		}
	}
}

// A ready claim's push row keeps main's start rule despite an earlier take's report awaiting its
// start: the named push start confirms the row, names its delivery rather than the old task,
// and settles the mark (turnStarted). A restored accepted take reports before its start, then
// registrations below and at the take contract leave a push row. Its own start and end retire
// that row; the next numbered take and a later one each get their own turn and finish by report.
//
// The negative controls are turnStarted reading reportedAhead without onTakePath, which leaves
// the push row unconfirmed, and keeping the mark on the push path, which gives the next take's
// start to the old task and leaves that take's turn-start deadline armed after its turn ends.
func TestAReadyPushRowsStartSettlesAnEarlierTakesReportBeforeTheNextTake(t *testing.T) {
	h := newBareTakeHarness(t)
	withWaits(&h.deps)
	h.manualTakes()
	c := reconnectFixture(StateReady)
	c.Pending.ConfirmedAt, c.Pending.TakenText, c.TaskTaken = epoch, c.Pending.Task, c.Pending.Number
	h.restore(c)
	h.helloOf(true, false)
	h.answerAsk(false)
	h.mustReport(nil)
	queuePushRowAcrossATakeContractChange(h)
	h.wantState(StateReady)
	if ahead := h.m.reportedAhead; ahead.task == 0 {
		t.Fatalf("fixture: the earlier take's mark is %+v, want its report awaiting a start", ahead)
	}
	push, before := h.pending().ID, len(h.records.of(turnStartedLine))

	h.must(StreamTurnStart{Claim: h.token, DeliveryID: push})

	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Errorf("the push row is %+v after its named start; want delivery %q confirmed", p, push)
	}
	starts := h.records.of(turnStartedLine)
	if len(starts) != before+1 {
		t.Fatalf("the push start wrote %d start lines, want one", len(starts)-before)
	}
	wantAttr(t, starts[before], "delivery", push)
	if task, named := starts[before].attr("task"); named {
		t.Errorf("the push start names task %s, want delivery %q and no task", task, push)
	}
	if ahead := h.m.reportedAhead; ahead.task != 0 {
		t.Errorf("after the push start the earlier take's mark is %+v, want no mark", ahead)
	}
	h.harness.must(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the push turn the claim holds %+v, want delivery %q retired", p, push)
	}
	wantNextTakesOwnTurnsAfterAPushRow(h)
}

// A working claim's push-path start settles an earlier take's report mark without giving that
// take the push row's turn (turnStartedWhileBusy). A restored working take has not seen its
// start, its hello's ask gets no answer, and its report arrives first. Registrations below and
// at the take contract leave a push row; its named start and end retire it. The next numbered
// take and a later one each get their own start and end lines, durable start, and report finish.
//
// The negative control is keeping reportedAhead in turnStartedWhileBusy's push path: the next
// take's start names the old task, records no start for the new take, and leaves its turn-start
// deadline armed after its turn ends.
func TestAWorkingPushRowsStartSettlesAnEarlierTakesReportBeforeTheNextTake(t *testing.T) {
	h := newBareTakeHarness(t)
	withWaits(&h.deps)
	h.manualTakes()
	c := reconnectFixture(StateWorking)
	c.Pending.TurnStarted = false
	h.restore(c)
	h.helloOf(true, false)
	h.mustReport(nil)
	queuePushRowAcrossATakeContractChange(h)
	h.wantState(StateWorking)
	if ahead := h.m.reportedAhead; ahead.task == 0 {
		t.Fatalf("fixture: the earlier take's mark is %+v, want its report awaiting a start", ahead)
	}
	push, before := h.pending().ID, len(h.records.of(turnStartedLine))

	h.must(StreamTurnStart{Claim: h.token, DeliveryID: push})

	starts := h.records.of(turnStartedLine)
	if len(starts) != before+1 {
		t.Fatalf("the push start wrote %d start lines, want one", len(starts)-before)
	}
	wantAttr(t, starts[before], "delivery", push)
	h.harness.must(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the push turn the claim holds %+v, want delivery %q retired", p, push)
	}
	wantNextTakesOwnTurnsAfterAPushRow(h)
}

// A known count keeps a mark for a future take turn through an earlier push turn, and gives the
// take its late start when that sequence comes (settleReportedAhead). The take reports turn 2
// before any start frame; registrations leave a push row whose own turn is turn 1. That turn
// retires the push row without consuming turn 2's mark, then the late start and end settle it.
// Two later takes each start their own turn and finish by report.
//
// The negative control is clearing reportedAhead unconditionally on a push-path start: the
// earlier push turn loses the mark, and the late take start names no task.
func TestAPushRowsEarlierStartKeepsATakesFutureReportedStart(t *testing.T) {
	h := newTakeHarnessOf(t, queuedClaim(), withWaits)
	h.manualTakes()
	h.reach(StateReady)
	number := h.takeOf("the take whose turn is still to come")
	h.reportOf(2, number)
	queuePushRowAcrossATakeContractChange(h)
	want := aheadReport{task: number, sequence: 2}
	if ahead := h.m.reportedAhead; ahead != want || !h.m.turns.known || h.m.turns.ended != 0 {
		t.Fatalf("fixture: mark %+v, known=%t, ended=%d; want %+v and a known count of no ends",
			ahead, h.m.turns.known, h.m.turns.ended, want)
	}
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: h.pending().ID})
	if ahead := h.m.reportedAhead; ahead != want {
		t.Fatalf("after the earlier push start the mark is %+v, want future turn's mark %+v kept", ahead, want)
	}
	h.harness.must(StreamTurnEnd{Claim: h.token})
	before := len(h.records.of(turnStartedLine))

	h.must(StreamTurnStart{Claim: h.token})

	starts := h.records.of(turnStartedLine)
	if len(starts) != before+1 {
		t.Fatalf("the late take start wrote %d start lines, want one", len(starts)-before)
	}
	wantAttr(t, starts[before], "task", strconv.FormatUint(number, 10))
	if ahead := h.m.reportedAhead; ahead.task != 0 {
		t.Errorf("after the late take start the mark is %+v, want no mark", ahead)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantNextTakesOwnTurnsAfterAPushRow(h)
}

// wantNextTakesOwnTurnsAfterAPushRow follows two numbered takes after the reported take and push
// turn: each gets its own start and end, a durable TurnStarted, no turn-start wait after its turn,
// and its own report's finish. The second proves that the first report leaves no inherited start.
func wantNextTakesOwnTurnsAfterAPushRow(h *takeHarness) {
	h.t.Helper()
	for i, task := range []string{"the next take", "a later take"} {
		h.must(RequestDeliver{Claim: h.token, Task: task})
		number := h.pending().Number
		h.mustTake()
		starts, ends := len(h.records.of(turnStartedLine)), len(h.records.of(turnEndedLine))

		h.must(StreamTurnStart{Claim: h.token})

		lines := h.records.of(turnStartedLine)
		if len(lines) != starts+1 {
			h.t.Fatalf("task %d's start wrote %d start lines, want one", number, len(lines)-starts)
		}
		wantAttr(h.t, lines[starts], "task", strconv.FormatUint(number, 10))
		if p := h.pending(); p.Number != number || !p.TurnStarted {
			h.t.Errorf("after task %d's start memory holds %+v, want its take with TurnStarted true", number, p)
		}
		if p := h.store.load(h.token).Pending; p == nil || p.Number != number || !p.TurnStarted {
			h.t.Errorf("after task %d's start the store holds %+v, want its take with TurnStarted true", number, p)
		}
		if h.armed(TimerTurnStart) {
			h.t.Errorf("task %d's turn-start deadline is armed after its start, want it disarmed", number)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		lines = h.records.of(turnEndedLine)
		if len(lines) != ends+1 {
			h.t.Fatalf("task %d's end wrote %d end lines, want one", number, len(lines)-ends)
		}
		wantAttr(h.t, lines[ends], "task", strconv.FormatUint(number, 10))
		if h.m.takeAwaitsTurn() {
			h.t.Errorf("after task %d's turn its take still awaits a turn, want no turn awaited", number)
		}
		if h.armed(TimerTurnStart) {
			h.t.Errorf("task %d's turn-start deadline is armed after its end, want it disarmed", number)
		}
		h.reportOf(uint64(i+3), number)
		if p := h.claim().Pending; p != nil {
			h.t.Fatalf("after task %d's own report the claim holds %+v, want that task finished", number, p)
		}
		if p := h.store.load(h.token).Pending; p != nil {
			h.t.Fatalf("after task %d's own report the store holds %+v, want that task finished", number, p)
		}
	}
}

// A push row on a take claim keeps main's turn-end rule while an earlier take's turn is still
// recorded (turnsTask): its end clears the compaction a false death dropped (lostCompaction), so
// the next running verdict gives nothing back. A take's report arrives before its start while
// the claim is ready. A compaction begins, then the start arrives under it. Registrations below
// and at the take contract leave a push row queued between them. With no plugin source, both
// registrations stand. A gone verdict drops the compaction, the relaunch's lifecycle check gets
// no answer, and the compaction ends while dropped. The push turn ends before the running verdict.
//
// The negative control is turnEnded reading turnsTask without onTakePath: the push row takes
// the take-end branch, keeps the dropped compaction, and the running verdict gives it back.
func TestAnEndOverAPushRowOnATakeClaimClearsTheDroppedCompactionDespiteAnEarlierTakesTurn(t *testing.T) {
	h := newBareTakeHarness(t)
	h.manualTakes()
	h.deps.Store = &epochStore{memStore: h.store, epoch: 1, unanswered: 1}
	c := reconnectFixture(StateReady)
	c.TreeEpoch = 1
	c.Pending.ConfirmedAt, c.Pending.TakenText, c.TaskTaken = epoch, c.Pending.Task, c.Pending.Number
	h.restore(c)
	h.helloOf(true, false)
	h.answerAsk(false)
	h.mustReport(nil)
	release, compacted := h.compactHeld()
	t.Cleanup(release)
	h.must(StreamTurnStart{Claim: h.token})
	queuePushRowAcrossATakeContractChange(h)
	dropCompactionAtFalseDeath(h, errUnanswered)
	release()
	if err := testwait.Receive(t, "the dropped compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("compaction answered %v, want ErrCompactProcessGone", err)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.observe(runtime.Alive)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if c.State != StateIdle || c.Compacting {
			t.Errorf("after the running verdict the claim is %s, compacting=%t; want idle and no compaction", c.State, c.Compacting)
		}
	}
	if lines := h.logs.lines("the compaction of the claim's session is over"); len(lines) != 0 {
		t.Errorf("the running verdict gave back %d dropped compactions; want none after the push turn ended", len(lines))
	}
}

// A death that takes a confirmed task back from a turn writes a record that keeps the told record
// of the earlier launch's end it replaced (EndedWork.Earlier) and names the id its take-back gave
// the task (EndedWork.TookBack), and the let-go of the death's relaunch leaves that id on the
// record, as main's does: main's relaunch record table holds that record for a death in a turn
// (relaunchRecordRow.run). The claim is restored working on a plugin that takes tasks, holding a
// confirmed push row, its record an earlier launch's end that tells; the runtime's verdict that the
// process is gone takes the task back and relaunches the claim.
//
// The negative control is letGo clearing the id for every claim the take model keeps
// (keepsTakeBookkeeping, which takeClaim makes true for this push row): the record names no id.
func TestADeathsTakeBackOfAPushRowOnATakeClaimKeepsItsIDThroughTheRelaunch(t *testing.T) {
	h := newBareTakeHarness(t)
	h.restore(pushRowWorkingOnATakeClaim("an older delivery"))
	wantPushRowOnATakeClaim(h)
	confirmed := h.pending().ID

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	taken := h.pending()
	if taken.ID == confirmed || !taken.Interrupted || !taken.ConfirmedAt.IsZero() {
		t.Fatalf("fixture: the death left %+v pending, want task %q taken back from its turn", taken, confirmed)
	}
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Died || e.Earlier == nil || e.TookBack != taken.ID {
			t.Errorf("after the relaunch the record is %+v; want the death's, keeping the earlier end and naming the take-back's id %q",
				e, taken.ID)
		}
	}
}

// A verdict that finds the process running ends a false death whose record replaced the told
// record of an earlier launch's end, and puts that record back as it stood (reportedProcess), the
// id an earlier death's take-back gave a task (EndedWork.TookBack) included, as main's read does.
// The claim is restored working on a plugin that takes tasks, holding a confirmed push row, its
// record such an earlier end. The runtime's verdict that the process is gone takes the task back,
// the store does not answer the relaunch's lifecycle check, so the claim keeps its process, and the
// runtime's next verdict finds that process running.
//
// The negative control is reportedProcess clearing the id for every claim the take model keeps
// (keepsTakeBookkeeping, which takeClaim makes true for this push row): the record put back names
// no id.
func TestARunningVerdictOverAPushRowOnATakeClaimPutsBackTheEarlierRecordWhole(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.Store = &epochStore{memStore: h.store, epoch: 1, unanswered: 1}
	c := pushRowWorkingOnATakeClaim("an older delivery")
	c.TreeEpoch = 1
	earlier := c.EndedWork
	earlier.TookBack = "the id an earlier death's take-back gave its task"
	c.EndedWork = earlier
	h.restore(c)
	wantPushRowOnATakeClaim(h)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); !errors.Is(err, errUnanswered) {
		t.Fatalf("the death answered %v, want the relaunch's unanswered lifecycle check", err)
	}
	if e := h.claim().EndedWork; !e.Died || e.Earlier == nil || e.Earlier.TookBack != earlier.TookBack {
		t.Fatalf("fixture: the death's record is %+v, want one keeping the earlier end", e)
	}

	h.observe(runtime.Alive)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; e.Died || e.Cause != earlier.Cause || e.TookBack != earlier.TookBack {
			t.Errorf("after the running verdict the record is %+v; want the earlier end put back with its id %q",
				e, earlier.TookBack)
		}
	}
}

// pushRowWorkingOnATakeClaim is a claim working on a plugin that takes tasks, holding a confirmed
// push row (Number == 0), its record the told end of the launch before (EndedWork) told by toldBy.
func pushRowWorkingOnATakeClaim(toldBy string) Claim {
	c := fixture(StateWorking)
	c.PluginContract = testTakeContract
	c.EndedWork = EndedWork{At: epoch.Add(-time.Hour), Cause: "an earlier launch ended", Generation: c.Generation - 1,
		Turn: true, TaskTurn: true, Reported: true, Told: true, ToldBy: toldBy}
	return c
}

// wantPushRowOnATakeClaim holds the fixture to a claim whose plugin takes tasks holding a push
// row, the claim each test here is about.
func wantPushRowOnATakeClaim(h *takeHarness) {
	h.t.Helper()
	if c := h.claim(); c.PluginContract < h.deps.TaskTakeContract || h.deps.TaskTakeContract == 0 || c.Pending == nil || c.Pending.Number != 0 {
		h.t.Fatalf("fixture: plugin contract %d at switch %d, pending %+v; want a claim whose plugin takes tasks holding a push row",
			c.PluginContract, h.deps.TaskTakeContract, c.Pending)
	}
}

// queuePushRowAcrossATakeContractChange queues a push row between registrations below and at the
// take contract. The harness has no plugin source, so the lower contract's registration stands.
func queuePushRowAcrossATakeContractChange(h *takeHarness) {
	h.t.Helper()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: testTakeContract - 1})
	h.must(RequestDeliver{Claim: h.token, Task: "the push task"})
	h.register()
	wantPushRowOnATakeClaim(h)
}
