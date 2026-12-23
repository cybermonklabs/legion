package workflow

import "testing"

// A fail the check states decide of an attester's report tells each input it fails the words of
// that decision, whichever way the input goes back: an input whose implementation agent is busy
// keeps them on the start its agent wait holds, and an input whose return is already under way at
// the failed head is told them with the report it shares. The same fail by the tester's verdict
// carries no such words, since the report it sends back says why.
func TestAStatesFailTellsEachInputItFailsTheChecksWhereverItGoesBack(t *testing.T) {
	t.Parallel()
	const words = "these checks do not pass at c1: unit: no (failed)"
	unitFails := statesHeld("c", "c1", true, []string{"unit"}, no("unit", "failed"))
	failA := func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} }
	// busy has a's implementation agent working task m, so a's start waits for it.
	busy := func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: implementing(cImplA)})
	}
	// reworking has a's return already under way at a1, its passed head.
	reworking := func(s *State) {
		s.Tasks[0].State, s.Tasks[0].Pass = TaskRunning, 1
		s.Runs = putRun(s.Runs, Run{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 3, MovedBack: true, Given: true})
	}
	held := func(t *testing.T, s State, effects []Effect) (string, bool) {
		t.Helper()
		for _, e := range effects {
			if e.Kind == EffectAwaitAgent && e.Owe.Task == "a" {
				for _, w := range s.AgentWaiters {
					if w.Task == "a" && w.Start.Failed.Checks != e.Owe.Failed.Checks {
						t.Errorf("a's agent wait holds the checks %q, and its await_agent carries %q", w.Start.Failed.Checks, e.Owe.Failed.Checks)
					}
				}
				return e.Owe.Failed.Checks, true
			}
		}
		return "", false
	}
	shared := func(_ *testing.T, _ State, effects []Effect) (string, bool) {
		for _, e := range effects {
			if e.Kind == EffectLateReview && e.Late.Task == "a" && e.Late.ReworkHead == "a1" {
				return e.Late.Checks, true
			}
		}
		return "", false
	}
	for _, c := range []struct {
		name  string
		start State
		event Event
		read  func(*testing.T, State, []Effect) (string, bool)
		want  string
	}{
		{name: "an input whose agent is busy, by the states", start: with(attesting(), func(s *State) { busy(s); s.Tested = []TestedStates{unitFails} }),
			event: NewReport(200, statesC(failA)), read: held, want: words},
		{name: "an input whose agent is busy, by the verdict", start: with(attesting(), busy),
			event: NewReport(200, cReport(failA)), read: held},
		{name: "an input whose return is under way, by the states", start: with(cWaiting(statesC(nil), 2, unitFails), reworking),
			event: stateEvent(300), read: shared, want: words},
		{name: "an input whose return is under way, by the verdict", start: with(attesting(), func(s *State) {
			reworking(s)
			s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", bothInputs
		}), event: NewReport(200, cReport(failA)), read: shared},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			checks, found := c.read(t, got, effects)
			if !found {
				t.Fatalf("the fail emitted\n%s\nwant a's way back", encoded(effects))
			}
			if checks != c.want {
				t.Errorf("a's way back carries the checks %q, want %q; the fail emitted\n%s", checks, c.want, encoded(effects))
			}
		})
	}
}
