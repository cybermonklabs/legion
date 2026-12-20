package leancopy_test

import (
	"fmt"
	"os"
	"path/filepath"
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

// acquire rebuilds a session as doc.go's Acquire says: a new session's state, Opened when the run
// had it (the head row's parent), the log events only (effects discarded), then Recovered with
// empty lists. It answers what a new holder resumes: the state and Recovered's effects.
func acquire(step stepFn, events []agentsession.Event) (agentsession.State, []agentsession.Effect) {
	s, err := agentsession.Init(nil)
	if err != nil {
		panic(err)
	}
	for _, e := range events {
		if _, ok := e.(agentsession.Opened); ok || isLogEvent(e) {
			s, _ = step(s, e)
		}
	}
	return step(s, agentsession.Recovered{})
}

// resumedEnded says what a new holder resumes of a turn whose turn_ended the log holds: the turn
// still open, or a StartTurn, CallModel or RunTool for it. "" means nothing.
func resumedEnded(step stepFn, events []agentsession.Event) string {
	ended := map[int64]bool{}
	for _, e := range events {
		if te, ok := e.(agentsession.TurnEnded); ok {
			ended[te.Turn] = true
		}
	}
	s, effects := acquire(step, events)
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

// stepOldTurnEnded is the core before the fix, kept as the replay check's control: it follows a
// turn_ended only while the turn is ending, so a replay without the limit or the failed compaction
// that ended a turn resumes it.
func stepOldTurnEnded(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if te, ok := e.(agentsession.TurnEnded); ok && !s.Lost && te.Seq > s.Seq && s.Phase != agentsession.Ending {
		s.Seq = te.Seq
		return s, nil
	}
	return agentsession.Step(s, e)
}

// stepOldCancelApplied follows a cancel_applied only under a standing cancel, as the core did
// before the limit and the failed compaction wrote one: a replay, which has no LimitReached, then
// runs the stopped turn on.
func stepOldCancelApplied(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if ca, ok := e.(agentsession.CancelApplied); ok && !s.Lost && ca.Seq > s.Seq && s.Cancel != agentsession.Cancelling {
		s.Seq = ca.Seq
		return s, nil
	}
	return agentsession.Step(s, e)
}

// A new holder that rebuilds a session from its log, as doc.go's Acquire says, resumes no turn
// whose turn_ended the log holds: for every cut of the generated valid runs and for the two saved
// schedules of a limit and a failed compaction. The same check fails on a core that follows a
// turn_ended only while the turn is ending, and on one that follows a cancel_applied only under a
// standing cancel.
func TestAcquireResumesNoEndedTurn(t *testing.T) {
	var cuts, ended int
	controls := map[string]stepFn{"turn_ended only while ending": stepOldTurnEnded,
		"cancel_applied only under a standing cancel": stepOldCancelApplied}
	planted := map[string][]string{}
	check := func(name string, events []agentsession.Event) {
		for i := 1; i <= len(events); i++ {
			if !isLogEvent(events[i-1]) {
				continue
			}
			cuts++
			if _, ok := events[i-1].(agentsession.TurnEnded); ok {
				ended++
			}
			if got := resumedEnded(agentsession.Step, events[:i]); got != "" {
				t.Errorf("%s, cut after events[%d] %s: %s", name, i-1, leancopy.FormatEvent(events[i-1]), got)
			}
			for control, step := range controls {
				if got := resumedEnded(step, events[:i]); got != "" {
					planted[control] = append(planted[control], fmt.Sprintf("%s, cut after events[%d]: %s", name, i-1, got))
				}
			}
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength).events)
	}
	saved := schedules(t)
	for _, name := range []string{"replay-limit.sched", "replay-failed-compaction.sched"} {
		r, ok := saved[name]
		if !ok {
			t.Fatalf("UNKNOWN: testdata/schedules holds no %s", name)
		}
		check(filepath.Join("schedule", name), r.events)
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
