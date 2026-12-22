package workflow

import "testing"

func TestTheMergeGateWaitsOnlyForTheTasksItReads(t *testing.T) {
	t.Parallel()
	other := Task{ID: "o", Line: []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplB, Implements: true},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}, At: 1, State: TaskRunning}
	tester := func(id string, needs ...string) Task {
		return Task{ID: id, Needs: needs, AttestationTargets: needs, Line: []LineStep{{Phase: Testing, Role: Tester, Attests: true}}}
	}
	for _, tc := range []struct {
		name            string
		prepare         func(*State)
		hasLateEvidence bool
		want            int64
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
		}, want: 3, hasLateEvidence: true},
		{name: "an attester of the merging task holds its gate", prepare: func(s *State) {
			s.Tasks = append(s.Tasks, tester("t", "m"))
		}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := with(mergingTask(), tc.prepare)
			evidence := s.Evidence
			if tc.hasLateEvidence {
				s.Evidence = nil
			}
			// The report names the head that was already read. A second ancestry proof on
			// the report would replace the saved comparison before the gate can read it.
			got, effects := Step(s, NewReport(200, mReport(false)))
			if tc.hasLateEvidence {
				if m, _ := taskOf(got.Tasks, "m"); !WaitsAtMergeGate(m) {
					t.Fatalf("M reached place %d with wait %q before its attester passed", m.At, m.Wait)
				}
				for _, a := range evidence {
					got.Evidence = putAttestation(got.Evidence, a)
				}
				var settled []Effect
				got, settled = Step(got, NewSettle(201))
				effects = append(effects, settled...)
			}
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

func TestAnAttesterCanPassOrReturnAnInputAtItsOwnMergeGate(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{VerdictPass, VerdictFail} {
		t.Run(verdict, func(t *testing.T) {
			s := mergingTask()
			const worker = "LEG-7/tester-2"
			tester := Task{ID: "t", Needs: []string{"m"}, AttestationTargets: []string{"m"}, Line: []LineStep{
				{Phase: Testing, Role: Tester, Claim: worker, Attests: true},
			}}
			s.Tasks = append(s.Tasks, tester)
			s, _ = Step(s, NewReport(200, mReport(false)))
			if got := taskIn(t, s, "m"); !WaitsAtMergeGate(got) {
				t.Fatalf("M did not wait for its attester: %+v", got)
			}

			// T has joined the head M already passed. A consumer that does not attest M
			// has no start yet: it needs the actual merge, not this gated head.
			ordinary := tester
			ordinary.AttestationTargets = nil
			if _, ready := joinInputs(s.Tasks, ordinary); ready {
				t.Fatal("an ordinary dependent joined a task before its actual merge")
			}
			if got, ready := joinInputs(s.Tasks, tester); !ready || len(got) != 1 || got[0] != (Input{Key: "m", Head: "m1"}) {
				t.Fatalf("the named attester did not join the head at the gate: %v (ready %t)", got, ready)
			}
			tester.At, tester.State, tester.JoinedHead = 1, TaskRunning, "t1"
			tester.JoinedInputs = []Input{{Key: "m", Head: "m1"}}
			s.Tasks = putTask(s.Tasks, 1, tester)
			s.Runs = putRun(s.Runs, Run{Task: "t", Role: Tester, Place: 1, Claim: worker, Given: true, Entry: 2, Phase: Testing})
			r := Report{Key: "read-m", Task: "t", Role: Tester, Claim: worker, Generation: 3, Serving: 3,
				Entry: 2, Commit: "t1", Verdict: verdict, Record: "tests-of-m", Body: testBody,
				Read: AttestationRead{Task: "t", Position: 1, Entry: 2, Head: "t1", Inputs: tester.JoinedInputs}}
			if verdict == VerdictFail {
				r.FailedTasks = []string{"m"}
			}
			s, effects := Step(s, NewReport(201, r))
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					t.Fatalf("T's report of the gated head was refused: %s", e.Refuse.Code)
				}
			}
			evidence, present := evidenceOf(s.Evidence, "m", "t", 1)
			if !present || evidence.SourceHead != "m1" || evidence.Verdict != verdict {
				t.Fatalf("T's verdict of M at m1 was not recorded: %+v", s.Evidence)
			}
			s, _ = Step(s, NewSettle(202))
			m := taskIn(t, s, "m")
			if verdict == VerdictPass && (m.At != 3 || m.Wait != "" || m.Pass != 0) {
				t.Fatalf("M cannot start its retro and merge after T's pass: %+v", m)
			}
			if verdict == VerdictFail && (m.At != 1 || m.State != TaskRunning || m.Pass != 1) {
				t.Fatalf("T's failure did not return M to implementation: %+v", m)
			}
		})
	}
}
