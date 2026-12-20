package workflow

import (
	"fmt"
	"slices"
	"testing"
)

// A task's entry at its merge while a step whose pass went stale still has to run again there
// (Reruns not empty) owes, in the same output as the merge's own start, the start of the first of
// those reruns, or holds it for its busy agent (afterEntry, after enterReady; INFRA-3570 R24, R13,
// A8). The Lean copy's progress proof takes this as an engine premise (LEGION, 2026-12-20 17:22Z).
// Task a of the line implement 1, test 2, review 3, merge 4 stands at its review with the
// reviewer's step among its reruns (Reruns [3]); the reviewer's completion after an approval of the
// head moves it into its merge. That one step's effects owe the merger its start at place 4 and the
// reviewer's start at place 3 again in place.
func TestAMergeEntryOwesTheFirstRerunInTheSameOutput(t *testing.T) {
	t.Parallel()
	start := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		impl, tested := implementedRow(), testedRow(150)
		impl.Place, tested.Place = 1, 2
		s.Tasks[0].Line = []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester},
			{Phase: Reviewing, Role: Reviewer, Claim: cReviewer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}
		s.Tasks[0].At, s.Tasks[0].Reruns = 3, []int64{3}
		s.Runs = []Run{run(1, Implementer, cImplementer, 1), run(2, Tester, cTester, 1), run(3, Reviewer, cReviewer, 1)}
		s.Rows = []Row{impl, tested, {Task: "a", Place: 3, Role: Reviewer, Decision: ReviewDecision{State: DecisionApproved, Head: "h2"}}}
	})
	s, effects := rrStep(t, start, NewReport(200, reviewerReport()))
	var held []string
	for _, f := range effects {
		if f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent {
			held = append(held, fmt.Sprintf("%s %s@%d entry %d", f.Kind, f.Owe.Role, f.Owe.Place, f.Owe.Entry))
		}
	}
	t.Logf("effects %v; starts %v; a at %d, reruns %v", effectKinds(effects), held, s.Tasks[0].At, s.Tasks[0].Reruns)
	rerun := slices.ContainsFunc(effects, func(f Effect) bool {
		return (f.Kind == EffectOweTask || f.Kind == EffectAwaitAgent) && f.Owe.Task == "a" && f.Owe.Place == 3 && f.Owe.Role == Reviewer
	})
	if a := s.Tasks[0]; a.At != 4 || rrOwed(effects, Merger, 4) == 0 || !rerun {
		t.Fatalf("the move into the merge with reruns [3]: task at %d, the merger's start at place 4 owed %v, the reviewer's start at place 3 owed or held %v; want the task at its merge (4) and both starts in this output: %v",
			a.At, rrOwed(effects, Merger, 4) != 0, rerun, held)
	}
}
