package supervise

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The two turn messages as an operator and a production check read them: whole, and not as the
// constants that carry them. A reword would move the constant and leave a test that read the
// constant green, while every search that counts a turn's start against its end went quiet.
const (
	startedLine = "supervise: a turn started"
	endedLine   = "supervise: a turn ended"
)

// wantTurnLine is the one record of line, read from the records the handler kept rather than from
// the text the handler printed: what this holds is the attributes' own values, and one of them —
// the claim — is an attribute of the machine's logger rather than of the call site. delivery is
// the turn's task where it has one; empty means the line must carry no delivery key at all,
// which is how a turn that is no task's is told from one whose task is unnamed.
func wantTurnLine(t *testing.T, h *harness, line string, generation uint64, delivery string) {
	t.Helper()
	kept := h.records.of(line)
	if len(kept) != 1 {
		t.Fatalf("%q was written %d times, want once", line, len(kept))
	}
	r := kept[0]
	if r.level != slog.LevelInfo {
		t.Fatalf("%q is %s, want INFO", line, r.level)
	}
	if claim, ok := r.attr("claim"); !ok || claim.String() != string(h.token) {
		t.Fatalf("%q carries claim %v (present %v), want %s", line, claim, ok, h.token)
	}
	if got, ok := r.attr("generation"); !ok || got.Uint64() != generation {
		t.Fatalf("%q carries generation %v (present %v), want %d", line, got, ok, generation)
	}
	got, ok := r.attr("delivery")
	switch {
	case delivery == "" && ok:
		t.Fatalf("%q carries delivery %v; a turn that is no task's names none", line, got)
	case delivery != "" && !ok:
		t.Fatalf("%q carries no delivery, want %s", line, delivery)
	case delivery != "" && got.String() != delivery:
		t.Fatalf("%q carries delivery %v, want %s", line, got, delivery)
	}
}

// A turn's start and its end are the pair an operator counts against each other to read what the
// daemon did between them, so each of the three paths that put a claim in working writes the
// start, under the one message, and the turn's end writes the close. The line goes before the
// write that records the turn, never after it: the decision these lines exist for is a turn start
// whose claim write failed, and a line written after the write would leave exactly that decision
// silent.
func TestTheTurnLogLinesAreWrittenOnEveryPathIntoATurn(t *testing.T) {
	t.Parallel()
	// The first path: an agent_start this daemon read in a ready claim, which is the task's own
	// turn, so the line names the delivery. Its end closes the pair under the same task.
	t.Run("a turn of the task's own in a ready claim", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		delivery := h.pending().ID

		h.must(StreamTurnStart{Claim: testToken})

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, h.generation(), delivery)

		h.must(StreamTurnEnd{Claim: testToken})

		wantTurnLine(t, h, endedLine, h.generation(), delivery)
	})

	// A turn the daemon prompted nothing for — an Envoy notice, a person's steer — is no task's,
	// and the line names none rather than naming an empty one.
	t.Run("a turn that is no task's names no delivery", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)

		h.must(StreamTurnStart{Claim: testToken})

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, h.generation(), "")
	})

	// The second path: a restored claim asks the agent whether it is in a turn, and the agent
	// answers that it is. That turn is the delivery an earlier daemon sent, so the claim moves to
	// working with no agent_start of this daemon's own ever read, and the line is the only record
	// of a turn that started before this process existed.
	t.Run("a restored claim whose agent answers that it is streaming", func(t *testing.T) {
		restored := fixture(StateReady)
		h := newHarnessOf(t, restored)
		if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
			t.Fatalf("seed the restored delivery: %v", err)
		}
		h.conns.Register(testToken, h.conn)
		h.conn.SetStreaming(true)
		h.start(restored)

		h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, restored.Generation, restored.Pending.ID)
	})

	// The third path: the restored claim's task is dropped for its phase, and the same ask finds
	// the agent in a turn of its own. Nothing is pending, so the turn is no task's and the line
	// names no delivery; without it the claim's move to working would be the one such move the
	// log never recorded.
	t.Run("a claim whose task was dropped and whose agent is in a turn of its own", func(t *testing.T) {
		restored := fixture(StateReady)
		restored.Pending.Phase = phase.Implementing
		h := newHarnessOf(t, restored)
		if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
			t.Fatalf("seed the restored delivery: %v", err)
		}
		h.conns.Register(testToken, h.conn)
		h.conn.SetStreaming(true)
		h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
		h.start(restored)

		h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

		h.wantState(StateWorking)
		if p := h.claim().Pending; p != nil {
			t.Fatalf("pending = %+v, want the finished phase's task dropped", p)
		}
		wantTurnLine(t, h, startedLine, restored.Generation, "")
	})

	// A turn start whose claim write the database did not take writes its line all the same, with
	// the owed line beside it: the pair is what a reader of the log follows from the failure to
	// the repair, and the start line is exactly what the measured incident was missing. When the
	// write lands, the repair's line closes that story.
	t.Run("a start whose claim write failed, and the lines that follow it", func(t *testing.T) {
		h, _ := owedTurnStart(t)

		wantTurnLine(t, h, startedLine, h.generation(), "")
		owed := h.records.of("supervise: a claim write the database did not take")
		if len(owed) != 1 {
			t.Fatalf("the owed line was written %d times, want once", len(owed))
		}
		if owed[0].level != slog.LevelWarn {
			t.Fatalf("the owed line is %s, want WARN", owed[0].level)
		}
		if store, ok := owed[0].attr("store"); !ok || store.String() != "PutClaim" {
			t.Fatalf("the owed line carries store %v (present %v), want PutClaim", store, ok)
		}
		if _, ok := owed[0].attr("error"); !ok {
			t.Fatal("the owed line carries no error; the reason the write was refused is the whole of what it adds")
		}

		h.store.fail("PutClaim", nil)
		h.observe(runtime.Alive)

		repaired := h.records.of("supervise: a claim write the database did not take was made")
		if len(repaired) != 1 {
			t.Fatalf("the repaired line was written %d times, want once", len(repaired))
		}
		if repaired[0].level != slog.LevelInfo {
			t.Fatalf("the repaired line is %s, want INFO", repaired[0].level)
		}
		if store, ok := repaired[0].attr("store"); !ok || store.String() != "PutClaim" {
			t.Fatalf("the repaired line carries store %v (present %v), want PutClaim", store, ok)
		}
	})

	// A turn Oh My Pi starts under a compaction is no path into working — the claim is already
	// working for the compaction — but it is a turn all the same, and it writes the pair an
	// operator counts: the start where the compaction records the turn (turnStartedWhileBusy)
	// and the end where that turn ends (turnEnded). An end with no start before it says the
	// daemon never saw the turn begin, and the daemon saw this one.
	t.Run("a turn that runs under a compaction", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		release := h.conn.HoldCompact()
		compacted := make(chan error, 1)
		go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
		waitForCompacting(t, h)

		h.must(StreamTurnStart{Claim: testToken})
		h.mustQuiet(StreamTurnEnd{Claim: testToken})

		release()
		if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
			t.Fatalf("compact: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if starts, ends := h.records.of(startedLine), h.records.of(endedLine); len(starts) != len(ends) {
			t.Fatalf("the turn under the compaction wrote %d start lines and %d end lines, want them paired",
				len(starts), len(ends))
		}
		wantTurnLine(t, h, startedLine, h.generation(), "")
		wantTurnLine(t, h, endedLine, h.generation(), "")
	})
}

// Oh My Pi can begin a new run with no agent_end on its RPC stream for the run before: it goes on
// from a run whose end waits on a background job's result, or on a follow-up it queued. The claim
// then reads a second agent_start while it still holds the first turn open. The claim stays
// working, but its fence advances to the new run. The log closes the first turn, marked as an
// end the daemon did not read (endRead false), and opens the second (inOpenTurn true), each
// with the claim and its generation. The second run's own end closes it as every end does.
func TestAnAgentStartInsideAnOpenTurnClosesTheEarlierTurnInTheLog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	started := h.clock.Now().Add(time.Minute)
	h.advance(time.Minute)

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if got := h.claim().LastTurnStart; !got.Equal(started) {
		t.Fatalf("the claim's turn is dated %s after a new run began inside it, want the new start %s", got, started)
	}
	if got := h.store.load(testToken).LastTurnStart; !got.Equal(started) {
		t.Fatalf("the stored turn is dated %s after the new run began, want %s before any later write", got, started)
	}
	starts, ends := h.records.of(startedLine), h.records.of(endedLine)
	if len(starts) != 2 || len(ends) != 1 {
		t.Fatalf("the log holds %d starts and %d ends after a second agent_start with no agent_end between, want 2 and 1", len(starts), len(ends))
	}
	for _, line := range []struct {
		name  string
		r     loggedRecord
		key   string
		value bool
	}{
		{"the first turn's end", ends[0], "endRead", false},
		{"the second turn's start", starts[1], "inOpenTurn", true},
	} {
		if claim, ok := line.r.attr("claim"); !ok || claim.String() != string(h.token) {
			t.Errorf("%s carries claim %v (present %v), want %s", line.name, claim, ok, h.token)
		}
		if got, ok := line.r.attr("generation"); !ok || got.Uint64() != h.generation() {
			t.Errorf("%s carries generation %v (present %v), want %d", line.name, got, ok, h.generation())
		}
		if got, ok := line.r.attr(line.key); !ok || got.Bool() != line.value {
			t.Errorf("%s carries %s %v (present %v), want %v", line.name, line.key, got, ok, line.value)
		}
		if delivery, ok := line.r.attr("delivery"); ok {
			t.Errorf("%s names delivery %v, want none: neither run is a task's", line.name, delivery)
		}
	}

	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantState(StateIdle)
	if starts, ends := h.records.of(startedLine), h.records.of(endedLine); len(starts) != 2 || len(ends) != 2 {
		t.Fatalf("the log holds %d starts and %d ends once the second run ended, want them paired, 2 and 2", len(starts), len(ends))
	}
}

// A claim a restart restored in a turn has read no start of it (Machine.turnStartRead), so the
// first agent_start it reads may be the start of the turn an earlier daemon recorded. It writes no
// turn line for it: that start is no new run, and an end written for it would close a turn that
// still runs. That start is then the one this daemon read, so a later start in the same open turn
// is a new run and writes the pair.
func TestARestoredTurnsFirstStartWritesNoTurnLine(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	started := h.store.load(testToken).LastTurnStart
	h.restart()
	starts, ends := len(h.records.of(startedLine)), len(h.records.of(endedLine))
	h.advance(time.Microsecond)

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if s, e := len(h.records.of(startedLine))-starts, len(h.records.of(endedLine))-ends; s != 0 || e != 0 {
		t.Fatalf("a restored turn's replayed start wrote %d start lines and %d end lines, want none", s, e)
	}
	if got := h.store.load(testToken).LastTurnStart; !got.Equal(started) {
		t.Fatalf("the restored turn's first start changed its stored date to %s, want %s", got, started)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if s, e := len(h.records.of(startedLine))-starts, len(h.records.of(endedLine))-ends; s != 1 || e != 1 {
		t.Fatalf("a later start in the restored turn wrote %d start lines and %d end lines, want 1 and 1", s, e)
	}
	if got := h.store.load(testToken).LastTurnStart; !got.Equal(h.clock.Now()) {
		t.Fatalf("the next start left the stored turn dated %s, want %s", got, h.clock.Now())
	}
}

// turnLines is how many turn start lines and turn end lines the log holds.
func turnLines(h *harness) (int, int) {
	return len(h.records.of(startedLine)), len(h.records.of(endedLine))
}

// The wait for the task's turn runs out while Oh My Pi prepares that turn, the sweep sends the
// task again, and the shim answers the second send from its record: it replays the start of the
// turn it saw begin, naming the task's delivery id (shimwire's Dedupe). The agent ran one run, so
// the log holds one start line, and one end line once that run ends, naming the task.
func TestAReplayedStartOfTheRunningTurnWritesNoTurnLines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	shim := &shimmedConn{Conn: fake.NewConn()}
	h.conns.Register(testToken, shim)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	h.advance(testRPC)
	shim.agent(shimwire.AgentStart{})
	h.observe(runtime.Alive)

	h.must(StreamTurnStart{Claim: testToken})
	replays := 0
	for _, frame := range shim.takeReplayed() {
		start, ok := frame.(shimwire.AgentStart)
		if !ok {
			continue
		}
		if start.DeliveryID == "" {
			t.Fatal("the shim replayed a start that names no delivery: the test would prove nothing")
		}
		replays++
		h.must(StreamTurnStart{Claim: testToken, DeliveryID: start.DeliveryID})
	}
	if replays != 1 {
		t.Fatalf("the shim replayed %d starts, want 1: the test would prove nothing", replays)
	}
	h.wantState(StateWorking)
	if s, e := turnLines(h); s != 1 || e != 0 {
		t.Errorf("one run and the shim's replay of its start wrote %d start lines and %d end lines, want 1 and 0", s, e)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	if s, e := turnLines(h); s != 1 || e != 1 {
		t.Errorf("after the run's own end the log holds %d start lines and %d end lines, want 1 and 1", s, e)
	}
	ends := h.records.of(endedLine)
	if _, named := ends[len(ends)-1].attr("delivery"); !named {
		t.Error("the end line of the task's own run names no delivery")
	}
}

// Under a compaction, Oh My Pi begins a second run with no agent_end for the first. The log closes
// the first run before it opens the second. The counts are taken from the moment the compaction is
// taken, since reaching an idle claim ran a turn.
func TestASecondRunUnderACompactionClosesTheFirstInTheLog(t *testing.T) {
	t.Parallel()
	h, release, compacted := compactingIdle(t)
	startsBefore, endsBefore := turnLines(h)
	h.must(StreamTurnStart{Claim: h.token})
	if s, e := turnLines(h); s-startsBefore != 1 || e-endsBefore != 0 {
		t.Fatalf("the first run under the compaction wrote %d start lines and %d end lines, want 1 and 0: the test would prove nothing", s-startsBefore, e-endsBefore)
	}
	h.must(StreamTurnStart{Claim: h.token})
	s, e := turnLines(h)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if s-startsBefore != 2 || e-endsBefore != 1 {
		t.Errorf("two runs under a compaction with no agent_end between wrote %d start lines and %d end lines, want 2 and 1", s-startsBefore, e-endsBefore)
	}
}
