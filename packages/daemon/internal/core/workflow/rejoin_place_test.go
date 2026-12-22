package workflow

import (
	"slices"
	"testing"
)

// TestARejoinKeepsAnImplementationStepAndRestartsAttestingStepsAtTheFirst pins the one rule of
// rejoinAttester. Task m's line is its implementation (1), a review (2) and a test (3), both of which
// attest. A rejoin of m at its implementation step, at or before its last implementation step,
// joins it there, so it does not skip its implementation work (#11861's retry at the failed step;
// a rejoin at the first attesting step fails it). A rejoin of m at its test, past its last
// implementation step, restarts it at its review, its first attesting step, so both attesting steps
// read the corrected inputs (#11666's 5abe7e05; a rejoin at the current step fails it).
func TestARejoinKeepsAnImplementationStepAndRestartsAttestingStepsAtTheFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		at, place int64
	}{
		{name: "at its implementation step the task rejoins there", at: 1, place: 1},
		{name: "past its last implementation step the task restarts at its first attesting step", at: 3, place: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := mergingTask()
			m := &s.Tasks[0]
			m.Line = []LineStep{m.Line[0], {Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}, m.Line[1], m.Line[2], m.Line[3]}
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
