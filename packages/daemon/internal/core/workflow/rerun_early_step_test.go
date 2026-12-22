package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// cCritic is the claim of the deployment's critic, a step of the type review before the implementer.
const cCritic = "LEG-7/critic"

// earlyLine is a plan line of task a whose first step attests a's own task before its implementer
// (R24), on an attesting plan: `tester implementer`, or `critic implementer tester`.
type earlyLine struct {
	name  string
	steps []LineStep
	// early is the first step's role and claim, and its fail and its report in a run again.
	role, claim string
	fail, again func(entry int64, verdict string) Report
	// attests says whether the first step's run again attests a: only where no step after a's
	// implementer attests (onlyEarlyAttesters), as on `tester implementer`; on `critic implementer
	// tester` the tester alone attests a.
	attests bool
}

func earlyLines() []earlyLine {
	testerAt := func(entry int64, verdict string) Report {
		return testerReport(func(r *Report) {
			r.Key, r.Entry, r.Verdict = "tester-"+verdict+string(rune('0'+entry)), entry, verdict
		})
	}
	criticAt := func(entry int64, verdict string) Report {
		return Report{Key: "critic-" + verdict + string(rune('0'+entry)), Claim: cCritic, Role: "critic", Task: "a", Generation: 3,
			Serving: 3, Entry: entry, Commit: "h2", Verdict: verdict, Summary: "critic " + verdict}
	}
	return []earlyLine{
		{name: "tester implementer", steps: []LineStep{
			{Phase: Testing, Role: Tester, Claim: cTester, Type: TypeTesting, Attests: true},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		}, role: Tester, claim: cTester, fail: testerAt, again: testerAt, attests: true},
		{name: "critic implementer tester", steps: []LineStep{
			{Phase: StepPhase, Role: "critic", Claim: cCritic, Type: TypeReview, Attests: true},
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester, Type: TypeTesting, Attests: true},
		}, role: "critic", claim: cCritic, fail: criticAt, again: criticAt},
	}
}

// start is task a at the line's first step, its first run given, on an attesting plan.
func (l earlyLine) start() State {
	return with(atTesting(), func(s *State) {
		s.Attests = true
		s.Tasks[0].Line = l.steps
		s.Tasks[0].At = 1
		s.Runs = []Run{{Task: "a", Place: 1, Role: l.role, Claim: l.claim, Entry: 1, Given: true}}
		s.Rows = nil
	})
}

// earlyStep applies report at time at to s, failing the test on a refusal.
func earlyStep(t *testing.T, s State, at core.Time, report Report, what string) (State, []Effect) {
	t.Helper()
	got, effects := Step(s, NewReport(at, report))
	for _, e := range effects {
		if e.Kind == EffectRefuse {
			t.Fatalf("%s was refused: %+v", what, e)
		}
	}
	return got, effects
}

// toLastStepPass walks task a from its first step's fail to its last step's pass at h2: the first
// step goes on (R7), the implementer passes, and, where a tester follows, the tester passes. It
// answers the state after the go-on and the state after the last step's pass, with its effects.
func (l earlyLine) toLastStepPass(t *testing.T) (State, State, []Effect) {
	t.Helper()
	wentOn, _ := earlyStep(t, l.start(), 200, l.fail(1, VerdictFail), "the first step's fail")
	if a := wentOn.Tasks[0]; a.At != 2 || a.Pass != 0 {
		t.Fatalf("%s: after the first step's fail task a stands at %d with pass %d, want it gone on to step 2 with no pass counted", l.name, a.At, a.Pass)
	}
	s, effects := earlyStep(t, wentOn, 300, implementerReport(), "the implementer's pass")
	if len(l.steps) == 3 {
		s, effects = earlyStep(t, s, 400, testerPass(), "the last tester's pass")
	}
	return wentOn, s, effects
}

// A step that attests its own task before the task's implementation and failed there runs again
// once the task's last step passed (R24: "It runs again once the last step of the task passed"):
// on `tester implementer` the implementer's pass, and on `critic implementer tester` the tester's,
// enters the first step again at the task's passed head h2, not moved back and with no pass counted,
// owing its role entry 2 with the words of a run again. Until that run passes, the gate does not
// cover the task: a task that stood passed with the first step's failure and no run again is not
// attested. The fault it catches is a last step's pass that finishes the task with the failed step
// never run again (agents-b-red-revq-r24-rerun.patch).
func TestAStepThatFailedBeforeItsTasksImplementationRunsAgainOnceTheLastStepPasses(t *testing.T) {
	t.Parallel()
	for _, l := range earlyLines() {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			wentOn, again, effects := l.toLastStepPass(t)
			a := again.Tasks[0]
			if a.At != 1 || a.Pass != 0 || a.State != TaskRunning || a.PassedHead != "h2" {
				t.Fatalf("after the last step's pass task a = at %d, pass %d, %s, passed head %q; want it running at step 1 again, no pass counted, passed head h2",
					a.At, a.Pass, a.State, a.PassedHead)
			}
			owed := false
			for _, e := range effects {
				if e.Kind == EffectOweTask && e.Owe.Role == l.role && e.Owe.Place == 1 && e.Owe.Entry == 2 && !e.Owe.MovedBack &&
					e.Owe.Reason == RerunWords() {
					owed = true
				}
			}
			if !owed {
				t.Fatalf("the last step's pass owed %s, want the %s's task of entry 2 at step 1, not moved back, with the words of a run again", encoded(effects), l.role)
			}
			stood := with(wentOn, func(s *State) {
				s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].PassedHead = int64(len(l.steps)), TaskPassed, "h2"
			})
			if attesterCovered(stood, stood.Tasks[0]) && rerunOwed(stood, stood.Tasks[0]) != 1 {
				t.Fatalf("task a passed with its first step's failure and no run again is covered and owes no run again; want the run again of step 1 owed")
			}
		})
	}
}

// The run again of the failed first step that passes finishes the task as its last step's pass
// would have: it stands at its last step, passed or done, and the gate covers it. Where no step
// after a's implementer attests (`tester implementer`, onlyEarlyAttesters), the run again attests a:
// step 1 attests a while a stands there with its passed head, and its pass records its evidence of a
// at h2. Where one does (`critic implementer tester`), that step alone attests a: the critic's run
// again attests nothing and leaves no evidence. The faults it catches are a run again that moves the
// task on to its second step as an ordinary pass does (agents-b-red-revq-r24-rerun-pass.patch), a
// run again that never attests (agents-b-red-r24-no-fallback.patch, `tester implementer`), and a run
// again that attests where a later step attests (agents-b-red-r24-early-attests.patch, `critic
// implementer tester`).
func TestAStepsRunAgainThatPassesFinishesTheTaskAndAttestsItOnlyWithNoLaterAttester(t *testing.T) {
	t.Parallel()
	for _, l := range earlyLines() {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			_, again, _ := l.toLastStepPass(t)
			var want []string
			if l.attests {
				want = []string{"a"}
			}
			if inputs := attestedInputs(again, again.Tasks[0], 1); !slices.Equal(inputs, want) {
				t.Fatalf("step 1 of task a at its run again attests %v, want %v: it attests a only where no step after a's implementer attests", inputs, want)
			}
			done, _ := earlyStep(t, again, 500, l.again(2, VerdictPass), "the run again's pass")
			a := done.Tasks[0]
			if a.At != int64(len(l.steps)) || (a.State != TaskPassed && a.State != TaskDone) {
				t.Fatalf("after the run again's pass task a = at %d, %s; want it at its last step %d, passed or done", a.At, a.State, len(l.steps))
			}
			ev, ok := evidenceOf(done.Evidence, "a", "a", 1)
			if l.attests && (!ok || ev.Verdict != VerdictPass || ev.SourceHead != "h2" || ev.ReadHead != "h2") {
				t.Fatalf("the run again's evidence of a = %+v (%t), want a pass of step 1 at the passed head h2", ev, ok)
			}
			if !l.attests && ok {
				t.Fatalf("the run again's pass left evidence of a at step 1: %+v; want none, the tester after the implementer alone attests a", ev)
			}
			if !attesterCovered(done, a) {
				t.Fatal("after the run again's pass the gate does not cover task a")
			}
		})
	}
}

// A fail of the first step in its run again counts as one return (R24: "Each failure of that step in
// such a run again counts as one return"): the work goes back to the task's last implementation
// step, step 2, its pass counted and its run ending failed, returning to step 2; the implementer's
// next pass runs the first step again. The fault it catches is a fail in the run again that goes on
// as the first fail did (agents-b-red-revq-r24-rerun-fail.patch).
func TestAFailOfAStepsRunAgainReturnsTheWorkToTheLastImplementationStep(t *testing.T) {
	t.Parallel()
	for _, l := range earlyLines() {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			_, again, _ := l.toLastStepPass(t)
			back, effects := earlyStep(t, again, 500, l.again(2, VerdictFail), "the run again's fail")
			a := back.Tasks[0]
			if a.At != 2 || a.Pass != 1 {
				t.Fatalf("after the run again's fail task a = at %d, pass %d; want it back at its implementation step 2 with one pass counted", a.At, a.Pass)
			}
			ended := false
			for _, e := range effects {
				if e.Kind == EffectEndStep && e.Step.Place == 1 && e.Step.Role == l.role && e.Step.Result == ResultFailed && e.Step.ReturnedTo == 2 {
					ended = true
				}
			}
			if !ended {
				t.Fatalf("the run again's fail ended %s, want its run of step 1 ended failed, returning to step 2", encoded(effects))
			}
			implemented, _ := earlyStep(t, back, 600, implementerReport2(), "the implementer's pass after the return")
			if len(l.steps) == 3 {
				implemented, _ = earlyStep(t, implemented, 700, testerReport(func(r *Report) { r.Key, r.Entry = "tester-pass-2", 2 }), "the last tester's pass after the return")
			}
			if at := implemented.Tasks[0].At; at != 1 {
				t.Fatalf("after the last step passed again task a stands at %d, want step 1 run again once more", at)
			}
		})
	}
}

// implementerReport2 is the implementer's report of its second entry at h2.
func implementerReport2() Report {
	r := implementerReport()
	r.Key, r.Entry = "implementer-2", 2
	return r
}

// R24's run again is decided on the steps' states alone (rerunOwed): once task a's last step
// passes, on `tester implementer`, the tester at step 1 runs again where its row holds a failed
// completion or no completion at all, and not where its row holds a pass, whatever head its evidence
// of a names. The faults it catches are a decision keyed on heads
// (agents-b-red-r24-rekey-heads.patch: the pass whose evidence names h1, not a's passed head h2, owes
// a run again) and one that runs again only a failed step (agents-b-red-r24-no-pass-arm.patch: the
// step with no completion owes nothing).
func TestARunAgainIsOwedOnTheStepsStatesAlone(t *testing.T) {
	t.Parallel()
	line := earlyLines()[0].steps
	for _, c := range []struct {
		name     string
		row      Row
		evidence []Attestation
		want     int64
	}{
		{name: "a failed completion", row: Row{Task: "a", Place: 1, Role: Tester, Completed: 1, Verdict: VerdictFail}, want: 1},
		{name: "no completion", row: Row{Task: "a", Place: 1, Role: Tester}, want: 1},
		{name: "a pass whose evidence names another head", row: Row{Task: "a", Place: 1, Role: Tester, Completed: 1, Verdict: VerdictPass},
			evidence: []Attestation{{Task: "a", Attester: "a", Position: 1, SourceHead: "h1", ReadHead: "h1", Verdict: VerdictPass}}},
	} {
		s := with(atTesting(), func(s *State) {
			s.Attests = true
			s.Tasks[0].Line, s.Tasks[0].At, s.Tasks[0].PassedHead = line, 2, "h2"
			s.Rows, s.Evidence = []Row{c.row}, c.evidence
		})
		if got := rerunOwed(s, s.Tasks[0]); got != c.want {
			t.Errorf("%s: rerunOwed = %d, want %d: a run again is owed on the steps' states alone", c.name, got, c.want)
		}
	}
}
