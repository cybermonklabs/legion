package workflow

import "testing"

func TestTheMergeGateWaitsOnlyForTheTasksItReads(t *testing.T) {
	t.Parallel()
	other := Task{ID: "o", Line: []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplB, Implements: true},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}, At: 1, State: TaskRunning}
	tester := func(id string, needs ...string) Task {
		return Task{ID: id, Needs: needs, Line: []LineStep{{Phase: Testing, Role: Tester, Attests: true}}}
	}
	for _, tc := range []struct {
		name    string
		prepare func(*State)
		want    int64
	}{
		{name: "another merger does not hold the gate", prepare: func(s *State) { s.Tasks = append(s.Tasks, other) }, want: 3},
		{name: "a needed task holds the gate", prepare: func(s *State) {
			s.Tasks = append(s.Tasks, other)
			s.Tasks[0].Needs = []string{"o"}
		}, want: 2},
		{name: "another attester of a co-read input does not hold the gate", prepare: func(s *State) {
			s.Tasks = append(s.Tasks,
				Task{ID: "b", Line: implementing(cImplB), At: 1, State: TaskPassed, PassedHead: "b1", JoinedHead: "b1"},
				Task{ID: "c", Line: implementing(cImplD), Needs: []string{"m"}, State: TaskRunning},
				tester("t", "m", "b"), tester("u", "b", "c"))
			s.Evidence = []Attestation{
				{Task: "m", Attester: "t", Position: 1, Entry: 1, SourceHead: "m1", ReadHead: "t1", Verdict: VerdictPass},
				{Task: "b", Attester: "t", Position: 1, Entry: 1, SourceHead: "b1", ReadHead: "t1", Verdict: VerdictPass},
			}
		}, want: 3},
		{name: "an attester of the merging task holds its gate", prepare: func(s *State) {
			s.Tasks = append(s.Tasks, tester("t", "m"))
		}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := with(mergingTask(), tc.prepare)
			// The report names the head that was already read. A second ancestry proof on
			// the report would replace the saved comparison before the gate can read it.
			got, effects := Step(s, NewReport(200, mReport(false)))
			for _, effect := range effects {
				if effect.Kind == EffectRefuse {
					t.Fatalf("the report was refused: %+v", effect.Refuse)
				}
			}
			m, _ := taskOf(got.Tasks, "m")
			if m.At != tc.want || (m.Wait == WaitAttestation) != (tc.want == 2) {
				t.Fatalf("m stands at place %d, wait %q; want place %d, waiting for attestation only at place 2", m.At, m.Wait, tc.want)
			}
		})
	}
}
