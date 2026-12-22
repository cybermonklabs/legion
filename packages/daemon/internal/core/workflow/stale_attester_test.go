package workflow

import "testing"

func TestStaleTesterRunsWithoutReturningPassedTask(t *testing.T) {
	t.Parallel()
	for _, current := range []bool{false, true} {
		name := "stale"
		seen := "old"
		if current {
			name, seen = "current", "new"
		}
		t.Run(name, func(t *testing.T) {
			state := State{Issue: "LEG-12", Generation: 1, Attests: true,
				Tasks: []Task{{ID: "a", At: 3, State: TaskPassed, PassedHead: "new", JoinedHead: "new",
					PullHead: "new", PullState: PullRequestOpen,
					Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: "first", Implements: true},
						{Phase: Testing, Role: Tester, Claim: "tester", Type: TypeTesting, Attests: true},
						{Phase: Implementing, Role: Implementer, Claim: "last", Implements: true},
					}}},
				Runs: []Run{
					{Task: "a", Place: 2, Role: Tester, Claim: "tester", Entry: 1, Given: true},
					{Task: "a", Place: 3, Role: Implementer, Claim: "last", Entry: 1, Given: true},
				},
				Evidence: []Attestation{{Task: "a", Attester: "a", Position: 2, Entry: 1, SourceHead: seen, ReadHead: seen, Verdict: VerdictPass}},
			}
			got, effects := Step(state, NewSettle(2))
			if a := got.Tasks[0]; a.State != TaskPassed || a.At != 3 || a.Pass != 0 {
				t.Fatalf("task = %s at %d with %d returns; want to keep its last step passed without a return", a.State, a.At, a.Pass)
			}
			var starts []Owe
			for _, effect := range effects {
				if effect.Kind == EffectOweTask {
					starts = append(starts, effect.Owe)
				}
			}
			if current {
				if len(starts) != 0 {
					t.Fatalf("starts for a current pass = %+v, want none", starts)
				}
			} else if len(starts) != 1 || starts[0].Place != 2 || starts[0].Claim != "tester" || starts[0].Entry <= 1 {
				t.Fatalf("starts for a stale pass = %+v, want one new entry for the tester at step 2", starts)
			}
		})
	}
}
