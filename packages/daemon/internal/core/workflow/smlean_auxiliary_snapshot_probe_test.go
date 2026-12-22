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

func TestProbeAuxiliaryCannotShareAnAlreadyOwedMerger(t *testing.T) {
	for _, hold := range []bool{false, true} {
		s := auxiliaryGateState()
		s.RunningAgentsKnown = true
		i, _ := taskIndex(s.Tasks, "m")
		s.Tasks[i].Line = []LineStep{{Phase: Merging, Role: Merger, Claim: cTester}}
		s.Tasks[i].At, s.Tasks[i].Wait = 1, ""
		if hold {
			var effects []Effect
			s, effects = Step(s, NewAwaitAgent(200, Owe{Task: "m", Place: 1, Phase: Merging, Role: Merger, Claim: cTester}))
			if len(effects) < 1 || effects[0].Kind != EffectOweTask || !mergerHeld(s, "", agentIdentity{claim: cTester}) {
				t.Fatalf("ordinary merger start was not owed: effects=%+v state=%+v", effects, s)
			}
		} else {
			s.Tasks[i].State = TaskDone
		}
		out, effects := Step(s, NewAwaitAgent(201, Owe{Task: "t", Place: 1, Phase: Testing, Role: Tester, Claim: cTester,
			AuxiliaryRead: &AuxiliaryRead{Head: "ht", Inputs: []Input{{Key: "a", Head: "ha"}}}}))
		var starts, waits int
		for _, f := range effects {
			if f.Owe.Task != "t" || f.Owe.AuxiliaryRead == nil {
				continue
			}
			if f.Kind == EffectOweTask {
				starts++
			}
			if f.Kind == EffectAwaitAgent {
				waits++
			}
		}
		if !hold && (starts != 1 || waits != 0) {
			t.Fatalf("no-merger control: want one auxiliary start, got starts=%d waits=%d effects=%v", starts, waits, kindsOf(effects))
		}
		if hold && (starts != 0 || waits != 1) {
			t.Fatalf("ordinary merger still holds the same agent=%t; auxiliary also holds=%t; starts=%d waits=%d effects=%v",
				mergerHeld(out, "", agentIdentity{claim: cTester}), auxiliaryAgentHeld(out, agentIdentity{claim: cTester}),
				starts, waits, kindsOf(effects))
		}
	}
}

func oweMergerOnAuxiliaryTester(t *testing.T, s State) (State, Owe) {
	t.Helper()
	line := mergeLine("impl-z")
	line[1].Claim = cTester
	s.Tasks = append(s.Tasks, Task{ID: "z", Line: line, At: 2, State: TaskRunning, PassedHead: "hz",
		PullState: PullRequestOpen, PullHead: "hz", PullRepo: "owner/repo", PullNumber: 12})
	merge := Owe{Task: "z", Place: 2, Phase: Merging, Role: Merger, Claim: cTester}
	busy, effects := Step(s, NewAwaitAgent(200, merge))
	if owesMergerTo(effects, "z") != 1 || !mergerHeld(busy, "", agentIdentity{claim: cTester}) {
		t.Fatalf("the fixture must reserve the tester's claim for z's merger: %v", kindsOf(effects))
	}
	return busy, merge
}

func auxiliaryTesterOwe() Owe {
	return Owe{Task: "t", Place: 1, Phase: Testing, Role: Tester, Claim: cTester,
		AuxiliaryRead: &AuxiliaryRead{Head: "ht", Inputs: []Input{{Key: "a", Head: "ha"}}}}
}

func TestAnAuxiliaryWaitStartsWhenItsMergerReleasesTheAgent(t *testing.T) {
	t.Parallel()
	s := auxiliaryGateState()
	s.RunningAgentsKnown = true
	busy, merge := oweMergerOnAuxiliaryTester(t, s)
	waiting, effects := Step(busy, NewAwaitAgent(201, auxiliaryTesterOwe()))
	if len(waiting.AgentWaiters) != 1 || len(auxiliaryOwes(effects, "t")) != 0 {
		t.Fatalf("the extra test must wait without an entry while z's merger holds the claim: %v", kindsOf(effects))
	}
	if still, effects := Step(waiting, NewAgentAvailable(202, s.Generation)); len(still.AgentWaiters) != 1 || len(effects) != 0 {
		t.Fatalf("availability before the merger releases must keep the wait: %v", kindsOf(effects))
	}

	// The next load sees GitHub's merge of z. Taking it releases the merger's agent.
	i, _ := taskIndex(waiting.Tasks, "z")
	z := waiting.Tasks[i]
	z.PullState = PullRequestMerged
	waiting.Tasks = putTask(waiting.Tasks, i, z)
	free, effects := Step(waiting, NewAwaitAgent(203, merge))
	if taskIn(t, free, "z").State != TaskDone {
		t.Fatalf("the fixture must take z's own merge: %v", kindsOf(effects))
	}
	active, effects := Step(free, NewAgentAvailable(204, s.Generation))
	owes := auxiliaryOwes(effects, "t")
	if len(active.AgentWaiters) != 0 || len(owes) != 1 || owes[0].Entry != 8 || owes[0].Claim != cTester ||
		owes[0].AuxiliaryRead == nil || owes[0].AuxiliaryRead.Head != "ht" {
		t.Fatalf("the released claim must owe one fresh extra test and close the wait: %v, owes %+v", kindsOf(effects), owes)
	}
	if _, effects := Step(active, NewAgentAvailable(205, s.Generation)); len(effects) != 0 {
		t.Fatalf("repeated availability must not start a second extra test: %v", kindsOf(effects))
	}
}
