package workflow

import (
	"slices"
	"testing"
)

// An early review does not attest once the line has a review and test after implementation.
// Rejoining before or at the implementation step keeps the current place. Rejoining from the
// final test starts at the first eligible review, not the early review or the final test.
func TestARejoinKeepsAnImplementationStepAndRestartsAttestingStepsAtTheFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		at, place int64
	}{
		{name: "before its implementation step the task rejoins there", at: 1, place: 1},
		{name: "at its implementation step the task rejoins there", at: 2, place: 2},
		{name: "past its last implementation step the task restarts at its first eligible attester", at: 4, place: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := mergingTask()
			m := &s.Tasks[0]
			m.Line = []LineStep{
				{Phase: Reviewing, Role: "critic", Claim: cReviewer, Attests: true},
				m.Line[0],
				{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true},
				m.Line[1], m.Line[2], m.Line[3],
			}
			m.At, m.JoinAttempt = tc.at, 1
			st := &stepping{s: s, at: 300}
			st.rejoinAttester(0, false)
			got := st.s.Tasks[0]
			if got.At != tc.place || got.Wait != WaitJoin || got.JoinAttempt != 2 ||
				!slices.ContainsFunc(st.effects, func(e Effect) bool {
					return e.Kind == EffectJoin && e.Join.Task == "m" && e.Join.Place == tc.place && e.Join.Attempt == 2
				}) {
				t.Fatalf("m rejoined from %d at %d waiting for %q (attempt %d), effects %+v; want it at %d waiting for its join, attempt 2",
					tc.at, got.At, got.Wait, got.JoinAttempt, st.effects, tc.place)
			}
		})
	}
}
