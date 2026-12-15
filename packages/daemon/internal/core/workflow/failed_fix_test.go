package workflow

import (
	"slices"
	"testing"
)

// A failed fix (a step of the type implementation, LineStep.Implements) whose report names no step
// returns its work to the first step before it of the type implementation (returnTarget), or runs
// again itself where none stands before it; either way the return counts one review round, so the
// round cap tells as for any counted return (design row 5; the Lean copy's failed_fix_returns). A
// fix whose report names a step returns there, not counted, and a failed step that is no fix counts
// no round unless its caller counts a review round.
func TestAFailedFixIsACountedReturn(t *testing.T) {
	t.Parallel()
	fixerFails := Report{Key: "fixer-fail", Claim: cFixer, Role: "fixer", Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: "fix fails"}
	fixerNames1 := fixerFails
	fixerNames1.ReturnTo = 1
	secondFixing := with(refixing(), func(s *State) {
		s.Tasks[0].Line = []LineStep{
			{Phase: StepPhase, Role: "coder", Claim: cCoder, Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: "patcher", Claim: "LEG-7/patcher", Implements: true, Type: TypeImplementation},
			{Phase: StepPhase, Role: "fixer", Claim: cFixer, Implements: true, Type: TypeImplementation},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}
		s.Tasks[0].At = 3
		s.Runs = []Run{{Task: "b", Place: 1, Role: "coder", Claim: cCoder, Entry: 1, Given: true},
			{Task: "b", Place: 2, Role: "patcher", Claim: "LEG-7/patcher", Entry: 1, Given: true},
			{Task: "b", Place: 3, Role: "fixer", Claim: cFixer, Entry: 1, Given: true}}
		s.Rows = []Row{{Task: "b", Place: 1, Role: "coder", Claim: cCoder, Commit: "h1", Verdict: VerdictPass, Summary: "coded", Completed: 90},
			{Task: "b", Place: 2, Role: "patcher", Claim: "LEG-7/patcher", Commit: "h1", Verdict: VerdictPass, Summary: "patched", Completed: 100}}
	})
	onlyFix := with(fixing(), func(s *State) {
		s.Tasks[0].Line = []LineStep{
			{Phase: StepPhase, Role: "coder", Claim: cCoder, Implements: true, Type: TypeImplementation},
			{Phase: Testing, Role: Tester, Claim: cTester},
		}
	})
	for _, c := range []struct {
		name        string
		start       State
		report      Report
		at, rounds  int64
		returnedTo  int64
		tells       []string // the claims the round cap prompts, in order
		capNoticeAt int64    // the place the pr-blocked notice names, 0 for none
	}{
		{name: "a failed fix that names no step, with a step of the type implementation before it, returns there as a counted return",
			start: refixing(), report: fixerFails, at: 1, rounds: 1, returnedTo: 1},
		{name: "that counted return tells at the round cap",
			start: with(refixing(), func(s *State) { s.RoundCap = 1 }), report: fixerFails, at: 1, rounds: 1, returnedTo: 1,
			tells: []string{cCoder, cFixer}, capNoticeAt: 2},
		{name: "a failed fix with no step of the type implementation before it runs again itself, counted",
			start: fixing(), report: failsAt1("coder-fail", "coder", cCoder, "fix fails"), at: 1, rounds: 1, returnedTo: 1},
		{name: "a failed fix that is its task's only step of the type implementation runs again itself, counted",
			start: onlyFix, report: failsAt1("coder-fail", "coder", cCoder, "fix fails"), at: 1, rounds: 1, returnedTo: 1},
		{name: "a failed fix that names a step returns there, not counted",
			start: refixing(), report: fixerNames1, at: 1, rounds: 0, returnedTo: 1},
		{name: "a failed fix with two steps of the type implementation before it returns to the first, counted",
			start: secondFixing, report: fixerFails, at: 1, rounds: 1, returnedTo: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(c.start, NewReport(200, c.report))
			task := next.Tasks[0]
			if task.At != c.at || task.Pass != c.start.Tasks[0].Pass+1 || task.Rounds != c.start.Tasks[0].Rounds+c.rounds {
				t.Fatalf("task b at %d, pass %d, rounds %d; want at %d, pass %d, rounds %d; effects = %+v",
					task.At, task.Pass, task.Rounds, c.at, c.start.Tasks[0].Pass+1, c.start.Tasks[0].Rounds+c.rounds, effects)
			}
			end := effects[len(effects)-1]
			if end.Kind != EffectEndStep || end.Step.Result != ResultFailed || end.Step.ReturnedTo != c.returnedTo {
				t.Fatalf("last effect = %+v, want end_step failed returning to %d", end, c.returnedTo)
			}
			var told []string
			capNotice := int64(0)
			for _, e := range effects {
				switch {
				case e.Kind == EffectTell:
					told = append(told, e.Tell.Claim)
				case e.Kind == EffectNotice && e.Notice.Kind == NoticePullRequestBlocked:
					capNotice = e.Notice.Place
				}
			}
			if !slices.Equal(told, c.tells) || capNotice != c.capNoticeAt {
				t.Fatalf("the cap prompted %v and its notice named place %d; want %v and %d; effects = %+v", told, capNotice, c.tells, c.capNoticeAt, effects)
			}
		})
	}
}

// The control the row-5 rule leaves as it is: a failed tester, which is no fix, with a step of the
// type implementation before it, returns there and counts no round.
func TestAFailedTesterIsAnUncountedReturn(t *testing.T) {
	t.Parallel()
	report := testerReport(func(r *Report) { r.Key, r.Verdict, r.Summary = "tester-fail", VerdictFail, "tests fail" })
	start := atTesting()
	next, effects := Step(start, NewReport(200, report))
	if task := next.Tasks[0]; task.At >= start.Tasks[0].At || task.Rounds != start.Tasks[0].Rounds {
		t.Fatalf("task a at %d with rounds %d; want it returned before %d with rounds %d; effects = %+v",
			task.At, task.Rounds, start.Tasks[0].At, start.Tasks[0].Rounds, effects)
	}
}
