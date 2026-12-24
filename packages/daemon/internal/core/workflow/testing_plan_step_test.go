package workflow

import (
	"slices"
	"testing"
)

func checkerAt(tested ...TestedStates) State {
	return with(statesTesting(tested...), func(s *State) {
		s.Tasks[0].Line[2] = LineStep{Phase: StepPhase, Role: "checker", Claim: cChecker, Type: TypeTesting}
		s.Runs[2] = run(3, "checker", cChecker, 1)
	})
}

func checkerReport(verdict string, serial int64, known bool) Report {
	return Report{Key: "checker-" + verdict, Claim: cChecker, Role: "checker", Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: verdict, Summary: "checks ran", Record: "rec-check", Version: 1, Session: "s-checker",
		Serial: serial, SerialKnown: known}
}

func checkerTold(effects []Effect) []Notice {
	var told []Notice
	for _, e := range effects {
		if e.Kind == EffectNotice && e.Notice.Kind == NoticePhaseFinished && e.Notice.Role == "checker" {
			told = append(told, e.Notice)
		}
	}
	return told
}

// A step of the type testing of a role the plan defines is decided as the tester's step is. The
// checker's report on a test record that carries a serial holds no verdict, and the check states
// at the head it tested decide the step: a check that reads no returns the work to the
// implementer's step, and checks that read yes move the task on to the reviewer. States the record
// holds at the report decide at once. Where it holds none, the report moves nothing and tells the
// owner that it waits, and a state event decides it later. A report on a record with no serial is
// decided by its verdict whatever the states read.
func TestAPlanTestingStepIsDecidedByItsCheckStates(t *testing.T) {
	t.Parallel()
	failing := statesHeld("a", "h2", true, []string{"unit"}, no("unit", "failed"))
	passing := statesHeld("a", "h2", true, []string{"unit"}, yes("unit"))
	for _, c := range []struct {
		name        string
		held, later []TestedStates
		verdict     string
		serial      bool
		at          int64
	}{
		{name: "a pass on a serial record beside a check that reads no", held: []TestedStates{failing}, verdict: VerdictPass, serial: true, at: 2},
		{name: "a pass on a serial record beside checks that read yes", held: []TestedStates{passing}, verdict: VerdictPass, serial: true, at: 4},
		{name: "a pass on a serial record before any state, then a check that reads no", later: []TestedStates{failing}, verdict: VerdictPass,
			serial: true, at: 2},
		{name: "a pass on a serial record before any state, then checks that read yes", later: []TestedStates{passing}, verdict: VerdictPass,
			serial: true, at: 4},
		{name: "control: a pass on a record with no serial beside a check that reads no", held: []TestedStates{failing}, verdict: VerdictPass, at: 4},
		{name: "control: a fail on a record with no serial beside checks that read yes", held: []TestedStates{passing}, verdict: VerdictFail, at: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(checkerAt(c.held...), NewReport(200, checkerReport(c.verdict, 2, c.serial)))
			row, _ := rowOf(got.Rows, "a", 3, "checker")
			want := c.verdict
			if c.serial {
				want = ""
			}
			if row.Verdict != want || row.SerialKnown != c.serial || c.serial && (row.Serial != 2 || row.TestedHead != "h2") {
				t.Fatalf("the checker's row after its report = %s, want verdict %q, serial known %t", encoded(row), want, c.serial)
			}
			if c.later != nil {
				if at := got.Tasks[0].At; at != 3 {
					t.Fatalf("task a stands at %d after the pass on a serial record with no state held, want 3: the pass moves nothing", at)
				}
				if told := checkerTold(effects); len(told) != 1 || told[0].Phase != StepPhase || told[0].WaitsFor != WaitsForFence || told[0].Head != "h2" {
					t.Fatalf("the checker's notices of its wait = %s, want one of step at h2 waiting for the fence", encoded(told))
				}
				waiting := with(got, func(s *State) { s.Tested = c.later })
				got, effects = Step(waiting, NewTesting(300, CauseState, TestingWait{}))
			}
			if at := got.Tasks[0].At; at != c.at {
				t.Fatalf("task a stands at %d once its checker's report is decided, want %d; effects %s", at, c.at, encoded(effects))
			}
			if !c.serial || c.at != 2 {
				return
			}
			told := checkerTold(effects)
			if len(told) != 1 || told[0].Phase != StepPhase || told[0].Head != "h2" ||
				!slices.Equal(told[0].Failing, []FailingCheck{{Check: "unit", State: "no", Reason: "failed"}}) {
				t.Fatalf("the checker's notices of the return = %s, want one of step at h2 naming unit as failing", encoded(told))
			}
		})
	}
}
