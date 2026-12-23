package supervise

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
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
// daemon did between them, so each path that puts a claim in working writes the start, under the
// one message, and the turn's end writes the close. The line goes before the write that records
// the turn, never after it: the decision these lines exist for is a turn start whose claim write
// failed, and a line written after the write would leave exactly that decision silent.
func TestTheTurnLogLinesAreWrittenOnEveryPathIntoATurn(t *testing.T) {
	t.Parallel()
	// The first path: an agent_start this daemon read in a ready claim. A start takes no task, so
	// its line names none; the agent's take of the task's card in that run names the task, and the
	// turn's end closes the pair under it (takeTask, endTurn).
	t.Run("a turn of the task's own in a ready claim", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		delivery := h.pending().ID

		h.must(StreamTurnStart{Claim: testToken})

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, h.generation(), "")

		h.take()
		h.must(StreamTurnEnd{Claim: testToken})

		wantTurnLine(t, h, endedLine, h.generation(), delivery)
	})

	// A turn that takes no card of a task — an Envoy notice's, a person's steer — is no task's,
	// and the line names none rather than naming an empty one.
	t.Run("a turn that is no task's names no delivery", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)

		h.must(StreamTurnStart{Claim: testToken})

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, h.generation(), "")
	})

	// The second path: the agent takes the card of the task published to a ready claim before a
	// run of its starts, as Oh My Pi does with a card folded in between runs. The take opens the
	// task's turn (takeTask), so its line names the delivery. The agent_start of the run that reads
	// the card is a run of that turn: it writes no second start line, and the turn's end names the
	// task the take confirmed.
	t.Run("a take of the task's card in a ready claim", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		delivery := h.pending().ID

		h.take()

		h.wantState(StateWorking)
		wantTurnLine(t, h, startedLine, h.generation(), delivery)

		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})

		wantTurnLine(t, h, startedLine, h.generation(), delivery)
		wantTurnLine(t, h, endedLine, h.generation(), delivery)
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
		h.must(StreamTurnEnd{Claim: testToken})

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
// then reads a second agent_start while it still holds the first turn open. The claim stays in
// its turn, and nothing of it moves, but the log closes the first turn, marked as an end the
// daemon did not read (endRead false), and opens the second (inOpenTurn true), each with the claim
// and its generation. Without the two lines two runs read in the log as one turn, with no line at
// the second run's start. The second run's own end closes it as every end does.
func TestAnAgentStartInsideAnOpenTurnClosesTheEarlierTurnInTheLog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	started := h.claim().LastTurnStart
	h.advance(time.Minute)

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if got := h.claim().LastTurnStart; !got.Equal(started) {
		t.Fatalf("the claim's turn is dated %s after a run began inside it, want %s: the log follows the run, the claim does not", got, started)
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

	h.must(StreamTurnEnd{Claim: testToken})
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
	h.restart()
	starts, ends := len(h.records.of(startedLine)), len(h.records.of(endedLine))

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if s, e := len(h.records.of(startedLine))-starts, len(h.records.of(endedLine))-ends; s != 0 || e != 0 {
		t.Fatalf("a restored turn's replayed start wrote %d start lines and %d end lines, want none", s, e)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if s, e := len(h.records.of(startedLine))-starts, len(h.records.of(endedLine))-ends; s != 1 || e != 1 {
		t.Fatalf("a later start in the restored turn wrote %d start lines and %d end lines, want 1 and 1", s, e)
	}
}

// turnLines is how many turn start lines and turn end lines the log holds.
func turnLines(h *harness) (int, int) {
	return len(h.records.of(startedLine)), len(h.records.of(endedLine))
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
