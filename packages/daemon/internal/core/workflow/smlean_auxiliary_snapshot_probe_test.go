package workflow

import "testing"

func TestProbeAuxiliaryWaitBlocksTheSameOrdinaryAgent(t *testing.T) {
	s := auxiliaryGateState()
	s.RunningAgentsKnown = true
	aux, effects := Step(s, NewSettle(200))
	if len(auxiliaryOwes(effects, "t")) == 0 || !auxiliaryAgentHeld(aux, agentIdentity{claim: cTester}) {
		t.Fatalf("fixture owes no auxiliary test for the same claim: %+v", effects)
	}
	for _, held := range []bool{false, true} {
		input := aux
		if !held {
			// The same auxiliary runs are recorded but no auxiliary owe or open run holds an agent.
			input.Owed = nil
			input.OpenRuns = nil
		}
		input.Tasks = append(input.Tasks, Task{ID: "u", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}, At: 1, State: TaskRunning})
		input.RunningAgents = []AgentOccupant{{Task: "u", Place: 1, ClaimAgent: cTester}}
		got, _ := Step(input, NewAwaitAgent(201, Owe{Task: "u", Place: 1, Phase: Testing, Role: Tester, Claim: cTester}))
		if wait := taskIn(t, got, "u").Wait; (wait == WaitAgent) != held {
			t.Fatalf("auxiliary held=%t: ordinary tester wait=%q", held, wait)
		}
	}
}

func TestProbeAuxiliaryOweIsNotAnOrdinarySnapshotOccupant(t *testing.T) {
	for _, auxiliary := range []bool{false, true} {
		s := auxiliaryGateState()
		s.RunningAgentsKnown = true
		i, _ := taskIndex(s.Tasks, "t")
		s.Tasks[i].State = TaskRunning
		s.Tasks[i].At = 1
		o := Owe{Task: "t", Place: 1, Phase: Testing, Role: Tester, Claim: cTester}
		if auxiliary {
			s.Tasks[i].Wait = WaitAttestation
			o.AuxiliaryRead = &AuxiliaryRead{Head: "ht", Inputs: []Input{{Key: "a", Head: "ha"}}}
		}
		got, effects := Step(s, NewAwaitAgent(200, o))
		if len(got.Owed) != 1 || got.Owed[0].Task != "t" || got.Owed[0].Place != 1 || got.Owed[0].Auxiliary != auxiliary {
			t.Fatalf("auxiliary=%t: expected matching owed start, got %+v, effects %+v", auxiliary, got.Owed, effects)
		}
		want := 1
		if auxiliary {
			want = 0
		}
		if len(got.RunningAgents) != want {
			t.Fatalf("auxiliary=%t: snapshot %+v, want %d occupants", auxiliary, got.RunningAgents, want)
		}
	}
}
