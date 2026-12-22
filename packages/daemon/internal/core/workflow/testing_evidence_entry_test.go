package workflow

import (
	"slices"
	"testing"
)

// A states decision settles the evidence its report kept pending whatever the entry of the run that
// kept it: after a later run of the tester's step (the agent's next hand-off), which leaves the
// waiting report standing, a states pass settles the report's rows of the earlier entry as passes.
//
// The fault it catches is a decision that selects pending evidence by the latest run's entry (its
// control: settleTesterEvidence reading entry.Entry, which leaves both rows pending).
func TestAStatesPassSettlesItsReportsEvidenceOfAnEarlierEntry(t *testing.T) {
	t.Parallel()
	allYes := statesHeld("c", "c1", true, []string{"unit"}, yes("unit"))
	start := with(cWaiting(statesC(nil), 2, allYes), func(s *State) {
		s.Runs = slices.Clone(s.Runs)
		for i, r := range s.Runs {
			if r.Task == "c" && r.Role == Tester {
				s.Runs[i].Entry = 2
			}
		}
	})
	for _, a := range start.Evidence {
		if a.Attester == "c" && (a.Entry != 1 || a.Verdict != "") {
			t.Fatalf("the fixture's evidence %+v is not pending on entry 1", a)
		}
	}
	got, _ := Step(start, NewTesting(300, CauseState, TestingWait{}))
	settled := 0
	for _, a := range got.Evidence {
		if a.Attester != "c" {
			continue
		}
		if a.Verdict != VerdictPass {
			t.Fatalf("task c's evidence of input %s after the states pass is %q, want pass: the report's rows of entry 1 are settled "+
				"although the step's latest run is entry 2", a.Task, a.Verdict)
		}
		settled++
	}
	if settled != 2 {
		t.Fatalf("settled %d of task c's evidence rows, want both", settled)
	}
}
