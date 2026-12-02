package supervise

import (
	"errors"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A transport error does not mean the handoff ended. While the accepted take
// waits for its turn, a second handoff must not run until the first one's bound.
func TestTakeCompactionWithoutAnAnswerPreventsASecondHandoffUntilItsBound(t *testing.T) {
	h := waitsHarness(t)
	h.manualTakes()
	h.reach(StateReady)
	number := h.takeOf("implement the plan")
	h.conn.FailCompact(errBoom)
	if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, errBoom) {
		t.Fatalf("the first compaction answered %v, want the transport failure", err)
	}
	h.wantState(StateReady)

	h.conn.FailCompact(nil)
	if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("the second compaction answered %v while the first handoff may still run, want ErrCompactNotTaken", err)
	}
	if got := len(h.conn.Compactions()); got != 1 {
		t.Fatalf("the agent was asked for %d compactions before the bound, want one", got)
	}
	if p := h.pending(); p.Number != number || !p.awaitsStart() {
		t.Fatalf("pending %+v, want task %d still awaiting its turn", p, number)
	}

	h.advance(runtime.CompactTimeout)
	if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
		t.Fatalf("the compaction after the first handoff's bound answered %v", err)
	}
	if got := len(h.conn.Compactions()); got != 2 {
		t.Fatalf("the agent was asked for %d compactions after the bound, want two", got)
	}
}

func ladderTakeStuck(t *testing.T, notices *int, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := workingTakeClaim(t, append([]func(*Deps){func(d *Deps) {
		d.ProviderErrorRunReached = func(Claim, string) { *notices++ }
	}}, set...)...)
	for turn := range providerErrorRunTold {
		h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
		if turn+1 < providerErrorRunTold {
			h.climbs(turn+1, promptRetryDelay(turn+1))
		}
	}
	if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
		t.Fatalf("the run of provider errors is %d, want the %d at which it is handed on", got, providerErrorRunTold)
	}
	if *notices != 1 {
		t.Fatalf("the run was handed on %d times, want once", *notices)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle between the ladder's sends", got)
	}
	h.wantPrompts(ladderSends)
	return h
}

// handoffRefusedInATurn is what the pinned Oh My Pi answers a handoff asked for while a turn
// runs (`case "handoff"` in packages/coding-agent/src/modes/rpc/rpc-mode.ts of
// cybermonklabs/oh-my-pi at the pinned tag).
const handoffRefusedInATurn = "Cannot hand off while a response is in progress"

// takenBeforeACompaction is ladderStuck, on the current plugin, with the ladder's next step come:
// the owed task's value written again and the worker's take of it accepted, its turn still to
// come. It answers that take. This is what a compaction finds when it is asked for after the take
// and before its turn (departure 10 of dispatch://INFRA-2811's plan).
func takenBeforeACompaction(t *testing.T) (*takeHarness, taken) {
	t.Helper()
	notices := 0
	h := ladderTakeStuck(t, &notices, currentPlugin)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends]
	if p := h.pending(); p.Number != sent.Number || !p.awaitsStart() {
		t.Fatalf("after the ladder's step the claim holds %+v, want task %d's take awaiting its turn", p, sent.Number)
	}
	return h, sent
}

// compactHeld starts a compaction whose answer the claim's connection holds, and answers the call
// that lets the answer through and the channel Machine.Compact answers on.
func compactHeld(t *testing.T, h *takeHarness) (release func(), compacted chan error) {
	t.Helper()
	release = h.conn.HoldCompact()
	compacted = make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h.harness)
	return release, compacted
}

// wantTakeKept holds that the accepted take of sent stands as accepted left it, in memory and in
// the store: the same delivery and number, accepted at the same moment, its text kept, its turn
// still to come, and no note of a cut turn.
func (h *takeHarness) wantTakeKept(sent taken, accepted Delivery, when string) {
	h.t.Helper()
	p := h.pending()
	if p.ID != sent.DeliveryID || p.Number != sent.Number || !p.awaitsStart() || !p.ConfirmedAt.Equal(accepted.ConfirmedAt) ||
		p.TakenText != accepted.TakenText || p.Interrupted {
		h.t.Fatalf("%s the claim holds %+v, want task %d's take kept as it was accepted, %+v", when, p, sent.Number, accepted)
	}
	stored, ok := h.store.delivery(h.token)
	if !ok || !stored.awaitsStart() || !stored.ConfirmedAt.Equal(accepted.ConfirmedAt) || stored.TakenText != accepted.TakenText {
		h.t.Fatalf("%s the store holds %+v, want task %d's take kept as it was accepted", when, stored, sent.Number)
	}
}

// startLinesOf counts the start lines of turns given task number (startTurn).
func (h *takeHarness) startLinesOf(number uint64) int {
	n := 0
	for _, r := range h.records.of(turnStartedLine) {
		if task, ok := r.attr("task"); ok && task.String() == strconv.FormatUint(number, 10) {
			n++
		}
	}
	return n
}

// boundsHarness is a claim on the current plugin with R5's two bounds set, ready, every take of it
// driven by the test, and whatever else set changes of its deps.
func boundsHarness(t *testing.T, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := waitsHarness(t, append([]func(*Deps){currentPlugin}, set...)...)
	h.manualTakes()
	h.reach(StateReady)
	return h
}

// reconnectLater is the claim's shim losing its connection, its next one still to come.
func (h *takeHarness) reconnectLater() {
	h.t.Helper()
	h.must(StreamClosed{Claim: h.token})
	h.conns.Remove(h.token)
	h.conn = fake.NewConn()
}

// Row H1 of departure 10: the worker's take of the owed task is accepted, its turn still to come,
// when the compaction is asked for, and the compaction's end reaches the machine before that
// turn's start. The compaction is Oh My Pi's handoff, which aborts no turn: the pinned Oh My Pi
// parks the text the worker hands it while the handoff runs, and starts its turn once the handoff
// is over. So the take stands — its acceptance, its text and the handshake's confirmation — and
// nothing offers the task again, whether Oh My Pi wrote the handoff or refused it; the take's
// turn, when it starts, is the take's, and its report settles the task once. Taken back, as the
// daemon did around Oh My Pi's `compact`, the turn's report would name a task no take held, and
// the task would be offered and run a second time.
//
// Row H5 of departure 10 is the task no take holds: a take of it while the compaction runs is
// refused, the compaction's end writes its value once, and the worker takes it once. A claim that
// owes no task is offered nothing.
func TestTakeAcceptedBeforeACompactionIsKeptAndRunsOnce(t *testing.T) {
	for _, tc := range []struct{ name, refusal string }{
		{"the handoff shortens the session", ""},
		{"Oh My Pi refuses the handoff", handoffRefusedInATurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, sent := takenBeforeACompaction(t)
			accepted, handshake, writes := h.pending(), h.claim().Handshake, len(h.taskValues().written())
			var err error
			if tc.refusal == "" {
				release, compacted := compactHeld(t, h)
				h.wantTakeKept(sent, accepted, "under the compaction")
				release()
				err = <-compacted
			} else {
				h.conn.RefuseCompact(tc.refusal)
				err = h.m.Compact(h.ctx, testCompactInstructions)
			}
			if got := runtimeRefusalReason(err); got != tc.refusal || (tc.refusal == "" && err != nil) {
				t.Fatalf("compact answered %v, want %q", err, tc.refusal)
			}
			h.m.Wait()
			h.workerAsks()

			h.wantState(StateIdle)
			h.wantTakeKept(sent, accepted, "after the compaction's end")
			if got := h.claim().Handshake; got != handshake {
				t.Fatalf("the handshake is %+v after the compaction, want %+v: the take's confirmation stands", got, handshake)
			}
			if got := len(h.taskValues().written()); got != writes {
				t.Fatalf("%d values were written over the compaction, want none: the take is accepted, so nothing is offered", got-writes)
			}
			h.wantPrompts(ladderSends + 1)

			h.must(StreamTurnStart{Claim: h.token})
			if p := h.pending(); p.Number != sent.Number || !p.startRecorded() {
				t.Fatalf("after the turn's start the claim holds %+v, want task %d's take given that turn", p, sent.Number)
			}
			h.must(StreamTurnEnd{Claim: h.token})

			if p := h.claim().Pending; p != nil {
				t.Fatalf("after the turn's report the claim holds %+v, want task %d finished", p, sent.Number)
			}
			if got := h.claim().TaskFinished; got != sent.Number {
				t.Fatalf("the claim finished task %d, want %d", got, sent.Number)
			}
			h.wantFinishedOnce(finishedByReport)
			h.wantPrompts(ladderSends + 1)
		})
	}
	t.Run("a task no take holds is written once and taken once at the compaction's end", func(t *testing.T) {
		notices := 0
		h := ladderTakeStuck(t, &notices)
		owed := h.pending()
		h.manualTakes()
		release, compacted := compactHeld(t, h)
		h.wantRefused(HoldInTurn)
		writes := len(h.taskValues().written())

		release()
		if err := <-compacted; err != nil {
			t.Fatalf("compact: %v", err)
		}
		h.m.Wait()

		if got := len(h.taskValues().written()); got != writes+1 {
			t.Fatalf("%d values were written at the compaction's end, want one", got-writes)
		}
		h.mustTake()
		if p := h.pending(); p.Number != owed.Number || !p.awaitsStart() {
			t.Fatalf("after the take the claim holds %+v, want task %d's take awaiting its turn", p, owed.Number)
		}
		if got := len(h.taskValues().written()); got != writes+1 {
			t.Fatalf("%d values were written by the take, want only the one the compaction's end wrote", got-writes)
		}
	})
	t.Run("a claim that owes no task is offered nothing at the compaction's end", func(t *testing.T) {
		h := waitsHarness(t, currentPlugin)
		h.reach(StateIdle)
		takes, writes := len(h.prompts()), len(h.taskValues().written())

		if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
			t.Fatalf("compact: %v", err)
		}
		h.m.Wait()
		h.workerAsks()

		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v after the compaction, want no task", p)
		}
		if got := len(h.taskValues().written()); got != writes {
			t.Fatalf("%d values were written at the compaction's end, want none", got-writes)
		}
		h.wantPrompts(takes)
	})
}

// Row H2 of departure 10: the take's turn starts while the handoff still runs — Oh My Pi parked
// the take's text and started it as the handoff ended, before the handoff's answer reached the
// machine — so the start is the take's, decided and written as any start of a ready or idle
// claim is (turnStarted): its line names the task, the delivery records the turn started, and the
// claim stays working for that turn past the compaction's end. Its end and report may come before
// that end, or the end before it and the report after; the report settles the task once either way,
// and a finished task does not come back at the compaction's end. A foreign turn the start was
// given to, whose report says the take's text was held through it, gives the take its turn back,
// and the take's own turn settles it.
func TestTakeWhoseTurnStartsBeforeTheCompactionEndsIsGivenThatTurn(t *testing.T) {
	started := func(t *testing.T, h *takeHarness, sent taken) {
		t.Helper()
		before := h.startLinesOf(sent.Number)
		h.must(StreamTurnStart{Claim: h.token})
		if p := h.pending(); p.Number != sent.Number || !p.startRecorded() {
			t.Fatalf("after the start under the compaction the claim holds %+v, want task %d's take given that turn", p, sent.Number)
		}
		if stored, ok := h.store.delivery(h.token); !ok || !stored.startRecorded() {
			t.Fatalf("after the start under the compaction the store holds %+v, want the take's turn written started", stored)
		}
		if got := h.startLinesOf(sent.Number) - before; got != 1 {
			t.Fatalf("the start under the compaction wrote %d start lines naming task %d, want one", got, sent.Number)
		}
		h.wantState(StateWorking)
	}
	ended := func(t *testing.T, h *takeHarness, release func(), compacted chan error) {
		t.Helper()
		release()
		if err := <-compacted; err != nil {
			t.Fatalf("compact: %v", err)
		}
		h.m.Wait()
		h.workerAsks()
	}
	settledOnce := func(t *testing.T, h *takeHarness, sent taken) {
		t.Helper()
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v, want task %d finished", p, sent.Number)
		}
		h.wantFinishedOnce(finishedByReport)
		h.wantPrompts(ladderSends + 1)
		if value, held := h.taskValues().value(h.token); held && value.Number == sent.Number {
			t.Fatalf("the bucket holds %+v, want task %d's value deleted", value, sent.Number)
		}
	}
	t.Run("its turn runs on past the compaction's end", func(t *testing.T) {
		h, sent := takenBeforeACompaction(t)
		release, compacted := compactHeld(t, h)
		started(t, h, sent)
		ended(t, h, release, compacted)
		h.wantState(StateWorking)
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		settledOnce(t, h, sent)
	})
	t.Run("its end and its report come before the compaction's end", func(t *testing.T) {
		h, sent := takenBeforeACompaction(t)
		release, compacted := compactHeld(t, h)
		started(t, h, sent)
		h.must(StreamTurnEnd{Claim: h.token})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the report under the compaction the claim holds %+v, want task %d finished", p, sent.Number)
		}
		ended(t, h, release, compacted)
		h.wantState(StateIdle)
		settledOnce(t, h, sent)
	})
	t.Run("its end comes before the compaction's end and its report after", func(t *testing.T) {
		h, sent := takenBeforeACompaction(t)
		release, compacted := compactHeld(t, h)
		started(t, h, sent)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		ended(t, h, release, compacted)
		h.wantState(StateIdle)
		if p := h.pending(); p.Number != sent.Number || !p.startRecorded() {
			t.Fatalf("after the compaction's end the claim holds %+v, want task %d's turn run and its report to come", p, sent.Number)
		}
		h.mustReport(nil)
		settledOnce(t, h, sent)
	})
	t.Run("a foreign turn whose report says the take's text was held through it", func(t *testing.T) {
		h, sent := takenBeforeACompaction(t)
		release, compacted := compactHeld(t, h)
		started(t, h, sent)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.worker.sequence++
		h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: h.worker.sequence, Held: sent.Number})
		if p := h.pending(); p.Number != sent.Number || !p.awaitsStart() {
			t.Fatalf("after the foreign turn's report the claim holds %+v, want task %d's take awaiting its turn again", p, sent.Number)
		}
		ended(t, h, release, compacted)
		h.must(StreamTurnStart{Claim: h.token})
		h.must(StreamTurnEnd{Claim: h.token})
		settledOnce(t, h, sent)
	})
}

// Row H3 of departure 10: the claim's view of the worker's turns is not whole when the handoff
// starts — a hello's ask still waits for its answer — or the connection cuts while the handoff
// runs. Nothing takes the take back, and nothing gives it a note. An answer that the agent is in
// a turn, under the compaction, is the take's turn starting, given by the rule of every start
// (turnStarted), once: a replayed start frame after it is the same turn. An answer that the agent
// is in no turn leaves the take awaiting its turn. A turn's end the daemon never saw begin, under
// the compaction, marks the take as one whose turn may have run unseen, as such an end does
// outside one (blindTurnEnded), and a later let-go of the process takes it back as a cut turn.
func TestTakeKeptByACompactionOverACutViewIsGivenTheTurnTheAnswerReports(t *testing.T) {
	cuts := []struct {
		name string
		cut  func(t *testing.T, h *takeHarness) (func(), chan error)
	}{
		{"the view is cut when the handoff starts", func(t *testing.T, h *takeHarness) (func(), chan error) {
			h.reconnectLater()
			h.helloOf(true, false)
			return compactHeld(t, h)
		}},
		{"the connection cuts while the handoff runs", func(t *testing.T, h *takeHarness) (func(), chan error) {
			release, compacted := compactHeld(t, h)
			h.reconnectLater()
			h.helloOf(true, false)
			return release, compacted
		}},
	}
	for _, cut := range cuts {
		t.Run(cut.name, func(t *testing.T) {
			t.Run("an answer of a turn, then the turn's replayed start", func(t *testing.T) {
				h := boundsHarness(t)
				number := h.takeOf("implement the plan")
				release, compacted := cut.cut(t, h)

				h.answerAsk(true)
				if p := h.pending(); p.Number != number || !p.startRecorded() || p.Interrupted {
					t.Fatalf("after the answer the claim holds %+v, want task %d's take given the turn the answer reports", p, number)
				}
				h.must(StreamTurnStart{Claim: h.token})
				if got := h.startLinesOf(number); got != 1 {
					t.Fatalf("%d start lines name task %d, want one: the replayed start is the turn the answer admitted", got, number)
				}
				release()
				if err := <-compacted; err != nil && runtimeRefusalReason(err) != "" {
					t.Fatalf("compact: %v", err)
				}
				h.m.Wait()
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.reportOf(h.worker.sequence+1, number)
				h.wantRunOnce(number)
			})
			t.Run("an answer of no turn", func(t *testing.T) {
				h := boundsHarness(t)
				number := h.takeOf("implement the plan")
				release, compacted := cut.cut(t, h)

				h.answerAsk(false)
				h.wantAwaitingItsTurn(number, "after the answer")
				release()
				if err := <-compacted; err != nil && runtimeRefusalReason(err) != "" {
					t.Fatalf("compact: %v", err)
				}
				h.m.Wait()
				h.wantAwaitingItsTurn(number, "after the compaction's end")
				h.must(StreamTurnStart{Claim: h.token})
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.reportOf(h.worker.sequence+1, number)
				h.wantRunOnce(number)
			})
		})
	}
	t.Run("an end never seen begun, then a let-go", func(t *testing.T) {
		h := boundsHarness(t)
		h.takeRunsItsOwnTurn("the first task", 1, false)
		number := h.takeOf("implement the plan")
		release, compacted := compactHeld(t, h)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		release()
		if err := <-compacted; err != nil {
			t.Fatalf("compact: %v", err)
		}
		h.m.Wait()
		h.wantAwaitingItsTurn(number, "after the compaction's end")

		h.observe(runtime.Gone)

		h.wantState(StateLaunching)
		if ended := h.claim().EndedWork; !ended.TaskTurn {
			t.Fatalf("the let-go recorded %+v, want the task's turn recorded as cut off", ended)
		}
		if p := h.pending(); p.Number != number || p.taken() || !p.Interrupted {
			t.Fatalf("the let-go left %+v, want task %d taken back with the note of a cut turn", p, number)
		}
		h.wantTakenOnceMore(number, relaunchedAndTaken)
	})
}

// The same restart, and the agent does not answer the question: its get_state fails, so the
// restored claim stays working with the question armed. Then a turn starts — an Envoy follow-up —
// and ends. The turn is no task's: no take of the owed task was accepted, so its start gives it
// nothing (startOfTurn). The task stays pending and untaken through the turn, and the turn's end
// offers it, and the worker takes it.
func TestARestartWhileASessionIsBeingCompactedKeepsTheOwedTaskThroughATurnThatRanNoTake(t *testing.T) {
	h := restartedMidTakeCompaction(t)
	owed := h.pending().ID
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.connect()
	h.wantState(StateWorking)
	h.wantPrompts(ladderSends)

	h.must(StreamTurnStart{Claim: h.token})
	if got := h.claim().Pending; got == nil || got.ID != owed || got.taken() {
		t.Fatalf("after a start of no take the claim holds %+v, want the task %s still owed and untaken", got, owed)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	if got := h.claim().Pending; got == nil || got.ID != owed {
		t.Fatalf("after that turn's end the claim holds %+v, want the task %s still owed", got, owed)
	}
	h.mustTake()
	wantOwedTakenNext(t, h, owed)
}

// The same restart with the question unanswered, and the worker takes the owed task: its take is
// its word that its host is idle, so the turn the store recorded is over, and the take is
// accepted as a ready claim's is (takeInTurn). The next turn's start is that take's turn, as the
// first start after an accepted take is in a ready claim (turnStarted, startTakesTurn).
func TestARestartWhileASessionIsBeingCompactedGivesTheOwedTaskTheTurnAfterItsTake(t *testing.T) {
	h := restartedMidTakeCompaction(t)
	owed := h.pending().ID
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.connect()
	h.wantState(StateWorking)

	h.mustTake()
	if got := h.claim().Pending; got == nil || got.ID != owed || !got.awaitsStart() {
		t.Fatalf("after the worker's take the claim holds %+v, want the task %s taken and its turn still to come", got, owed)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if got := h.claim().Pending; got == nil || got.ID != owed || !got.startRecorded() {
		t.Fatalf("after the start the claim holds %+v, want the task %s in its take's turn", got, owed)
	}
	wantOwedTakenNext(t, h, owed)
}

func restartedMidTakeCompaction(t *testing.T) *takeHarness {
	t.Helper()
	notices := 0
	h := ladderTakeStuck(t, &notices)
	h.manualTakes()
	h.compactHeld()
	h.restart()
	h.wantState(StateWorking)
	return h
}

func wantOwedTakenNext(t *testing.T, h *takeHarness, owed string) {
	t.Helper()
	took := h.wantPrompts(ladderSends + 1)[ladderSends]
	if took.DeliveryID != owed {
		t.Fatalf("the worker took %+v, want its owed task %s", took, owed)
	}
}
