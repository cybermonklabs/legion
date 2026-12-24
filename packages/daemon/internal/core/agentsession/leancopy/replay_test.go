package leancopy_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

// schedules are the saved schedules of testdata/schedules, by file name.
func schedules(t testing.TB) map[string]run {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "schedules", "*.sched"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("UNKNOWN: testdata/schedules holds no saved schedule, so no saved schedule was compared")
	}
	out := map[string]run{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		start, events, err := leancopy.ParseSchedule(string(text))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		out[filepath.Base(file)] = run{start: start, events: events}
	}
	return out
}

// rebuild replays the first n events of a run as doc.go's Acquire says: a new session's state,
// Opened when the run had it (the head row's parent), then the log records only, effects discarded.
func rebuild(step stepFn, r run, n int) agentsession.State {
	s, err := agentsession.Init(agentsession.StateVersion, nil)
	if err != nil {
		panic(err)
	}
	for i, e := range r.events[:n] {
		if _, ok := e.(agentsession.Opened); ok || r.isLogged(i) {
			s, _ = step(s, e)
		}
	}
	return s
}

// acquire is a new holder after the first n events: the rebuilt state, then Recovered with empty
// lists. It answers the state and Recovered's effects.
func acquire(step stepFn, r run, n int) (agentsession.State, []agentsession.Effect) {
	return step(rebuild(step, r, n), agentsession.Recovered{})
}

// resumedEnded says what a new holder after the first n events resumes of a turn whose
// turn_ended the log holds: the turn still open, or a StartTurn, CallModel or RunTool for it. ""
// means nothing.
func resumedEnded(step stepFn, r run, n int) string {
	ended := map[int64]bool{}
	for _, e := range r.events[:n] {
		if te, ok := e.(agentsession.TurnEnded); ok {
			ended[te.Turn] = true
		}
	}
	s, effects := acquire(step, r, n)
	if ended[s.Turn] && s.Phase != agentsession.Idle {
		return fmt.Sprintf("turn %d is open (phase %d) though the log holds its turn_ended", s.Turn, s.Phase)
	}
	turnOf := map[agentsession.CallID]int64{}
	for _, c := range s.Calls {
		turnOf[c.ID] = c.Turn
	}
	for _, effect := range effects {
		switch e := effect.(type) {
		case agentsession.StartTurn:
			if ended[e.Turn] {
				return fmt.Sprintf("Recovered emits %+v for an ended turn", e)
			}
		case agentsession.CallModel:
			if ended[e.Turn] {
				return fmt.Sprintf("Recovered emits %+v for an ended turn", e)
			}
		case agentsession.RunTool:
			if ended[turnOf[e.Call]] {
				return fmt.Sprintf("Recovered emits %+v of turn %d, which the log ended", e, turnOf[e.Call])
			}
		}
	}
	return ""
}

// stepOldTurnEnded is the core before a turn_ended was followed in any phase, kept as the replay
// check's control: a replay that cannot see the stop that ended a turn resumes it.
func stepOldTurnEnded(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if te, ok := e.(agentsession.TurnEnded); ok && !s.Lost && te.Seq > s.Seq && s.Phase != agentsession.Ending {
		s.Seq = te.Seq
		return s, nil
	}
	return agentsession.Step(s, e)
}

// (A core that follows a cancel_applied only under a standing cancel is a planted fault of the
// Lean copy, Faults/CancelAppliedNeedsCancel: it makes the holder and a replay agree on a turn
// neither stops, so the theorem catches it, not this comparison.)

// stepOldLimit applies a limit's stop when LimitReached is fed, as the core did before the stop
// moved to the limit's cancel_applied: a tool's result that commits between the two then applies
// under the stop for the holder and without it for a replay.
func stepOldLimit(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	if lr, ok := e.(agentsession.LimitReached); ok && len(effects) > 0 && lr.Turn == s.Turn {
		next.Cancel = agentsession.Cancelling
		next.Code = agentsession.CodeCostLimit
		next.Calling = false
		if next.Phase == agentsession.Running && !slices.ContainsFunc(next.Calls, func(c agentsession.Call) bool {
			return c.Status != agentsession.Done
		}) {
			next.Phase = agentsession.Ending
		}
	}
	return next, effects
}

// stateDiff names the fields in which a rebuilt state differs from its holder's: what the turn is
// doing, the inputs it took, joined and waits on, the stop and the session.
func stateDiff(live, rebuilt agentsession.State) string {
	if live.Turn == rebuilt.Turn && live.Phase == rebuilt.Phase && live.Step == rebuilt.Step &&
		live.Calling == rebuilt.Calling && live.Cancel == rebuilt.Cancel && live.Code == rebuilt.Code &&
		live.Session == rebuilt.Session && slices.Equal(live.Started, rebuilt.Started) &&
		slices.Equal(live.Taken, rebuilt.Taken) && slices.Equal(live.Joined, rebuilt.Joined) &&
		slices.Equal(live.Waiting, rebuilt.Waiting) {
		return ""
	}
	return fmt.Sprintf("live turn %d phase %d step %d calling %v cancel %d code %s session %d started %v taken %v joined %v waiting %v; "+
		"rebuilt turn %d phase %d step %d calling %v cancel %d code %s session %d started %v taken %v joined %v waiting %v",
		live.Turn, live.Phase, live.Step, live.Calling, live.Cancel, live.Code, live.Session, live.Started, live.Taken,
		live.Joined, live.Waiting, rebuilt.Turn, rebuilt.Phase, rebuilt.Step, rebuilt.Calling, rebuilt.Cancel,
		rebuilt.Code, rebuilt.Session, rebuilt.Started, rebuilt.Taken, rebuilt.Joined, rebuilt.Waiting)
}

// holderDiffs compares, after each log record of a run, the holder's state with the state a new
// holder rebuilds from the log up to there.
func holderDiffs(step stepFn, name string, r run) (cuts int, diffs []string) {
	live := r.start
	for i, e := range r.events {
		live, _ = step(live, e)
		if !r.isLogged(i) {
			continue
		}
		cuts++
		if d := stateDiff(live, rebuild(step, r, i+1)); d != "" {
			diffs = append(diffs, fmt.Sprintf("%s, cut after events[%d] %s: %s", name, i, leancopy.FormatEvent(e), d))
		}
	}
	return cuts, diffs
}

// A new holder that rebuilds a session from its log, as doc.go's Acquire says, resumes no turn
// whose turn_ended the log holds: for every cut of the generated valid runs and for the saved
// schedules of a limit and a failed compaction. The same check fails on a core that follows a
// turn_ended only while the turn is ending.
func TestAcquireResumesNoEndedTurn(t *testing.T) {
	var cuts, ended int
	controls := map[string]stepFn{"turn_ended only while ending": stepOldTurnEnded}
	planted := map[string][]string{}
	check := func(name string, r run) {
		for i := 1; i <= len(r.events); i++ {
			if !r.isLogged(i - 1) {
				continue
			}
			cuts++
			if _, ok := r.events[i-1].(agentsession.TurnEnded); ok {
				ended++
			}
			if got := resumedEnded(agentsession.Step, r, i); got != "" {
				t.Errorf("%s, cut after events[%d] %s: %s", name, i-1, leancopy.FormatEvent(r.events[i-1]), got)
			}
			for control, step := range controls {
				if got := resumedEnded(step, r, i); got != "" {
					planted[control] = append(planted[control], fmt.Sprintf("%s, cut after events[%d]: %s", name, i-1, got))
				}
			}
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	saved := schedules(t)
	for _, name := range []string{"replay-limit.sched", "replay-failed-compaction.sched"} {
		r, ok := saved[name]
		if !ok {
			t.Fatalf("UNKNOWN: testdata/schedules holds no %s", name)
		}
		check(filepath.Join("schedule", name), r)
	}
	if cuts == 0 || ended == 0 {
		t.Fatalf("UNKNOWN: %d cuts, %d after a turn_ended, so the check saw nothing", cuts, ended)
	}
	for control := range controls {
		if len(planted[control]) == 0 {
			t.Errorf("the planted core (%s) passes the check", control)
			continue
		}
		t.Logf("the planted core (%s) failed %d cuts, first: %s", control, len(planted[control]), planted[control][0])
	}
	t.Logf("checked %d cuts, %d right after a turn_ended", cuts, ended)
}

// After each log record, the state a new holder rebuilds from the log matches its holder's in the
// turn, its phase and step, the model call, the stop, the session and the inputs taken, joined and
// waiting: over the generated valid runs (where tool results and gateway inputs commit between a
// driver's decision and its record) and the saved runs of a limit fed while a call runs and of a
// limit and a failed compaction. The same check fails on a core that applies a limit when it is
// fed.
func TestAcquireMatchesHolder(t *testing.T) {
	var cuts int
	var real []string
	planted := map[string][]string{}
	controls := map[string]stepFn{"a limit applied when it is fed": stepOldLimit}
	check := func(name string, r run) {
		n, diffs := holderDiffs(agentsession.Step, name, r)
		cuts += n
		real = append(real, diffs...)
		for control, step := range controls {
			_, diffs = holderDiffs(step, name, r)
			planted[control] = append(planted[control], diffs...)
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	saved := schedules(t)
	for _, name := range []string{"replay-limit-mid-tool.sched", "replay-failed-compaction.sched"} {
		r, ok := saved[name]
		if !ok {
			t.Fatalf("UNKNOWN: testdata/schedules holds no %s", name)
		}
		check(filepath.Join("schedule", name), r)
	}
	for _, d := range real {
		t.Error(d)
	}
	if cuts == 0 {
		t.Fatal("UNKNOWN: no cut was compared")
	}
	for control := range controls {
		if len(planted[control]) == 0 {
			t.Errorf("the planted core (%s) passes the check", control)
			continue
		}
		t.Logf("the planted core (%s) differs at %d cuts, first: %s", control, len(planted[control]),
			planted[control][0])
	}
	t.Logf("compared %d cuts", cuts)
}
