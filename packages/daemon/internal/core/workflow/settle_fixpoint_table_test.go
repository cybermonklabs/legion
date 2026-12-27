package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func sfImplStep() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "writer"}
}

func sfTestStep() LineStep {
	return LineStep{Phase: Testing, Role: Tester, Claim: "q", Attests: true, Agent: "tester"}
}

func sfPre(joined string, t Task, rows []Row, evidence []Attestation) State {
	w := Task{ID: "w", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, PassedHead: "hw", JoinedHead: "hw",
		JoinedInputs: []Input{{Key: "head:w", Head: "hw"}}, PullState: PullRequestMerged, PullHead: "hw"}
	u := Task{ID: "u", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
		Needs: []string{"w"}, PassedHead: "hu", JoinedHead: joined, JoinedInputs: []Input{{Key: "w", Head: "hw"}},
		PullState: PullRequestMerged, PullHead: joined}
	uPasses := Attestation{Task: "w", Attester: "u", Position: 1, Entry: 2, SourceHead: "hw", ReadHead: "ru",
		Verdict: VerdictPass}
	return State{
		Attests: true, Tasks: []Task{w, u, t},
		Rows: append([]Row{
			{Task: "w", Place: 1, Role: Implementer, Claim: "i", Commit: "hw", Completed: 2},
			{Task: "u", Place: 1, Role: Tester, Claim: "q", Commit: "hu", Verdict: VerdictPass, Completed: 3}}, rows...),
		Evidence:    append(evidence, uPasses),
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hw"},
		Runs: []Run{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "u", Place: 1, Role: Tester, Claim: "q", Entry: 2, Given: true}},
		RunningAgentsKnown: true,
		OpenRuns:           []OpenRun{{Task: "w", Place: 1, Role: Implementer, Claim: "i", Entry: 1}},
	}
}

func sfPassed(line LineStep) Task {
	return Task{ID: "t", Line: []LineStep{line}, At: 1, State: TaskPassed, Needs: []string{"u"},
		PassedHead: "h", JoinedHead: "h",
		JoinedInputs:      []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadCompared:      []Input{{Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}},
		ReadComparedKnown: true}
}

func sfRead(t Task) Task {
	held := Input{Key: "attestation:w:u:1", Head: "ru"}
	t.JoinedInputs = append([]Input{held}, t.JoinedInputs...)
	t.ReadCompared = append([]Input{held}, t.ReadCompared...)
	return t
}

func sfAfterEvent(s State) State {
	out, _ := Step(s, NewPullRequest(4, PullRequestEvent{Task: "w",
		PullRequest: PullRequest{State: PullRequestOpen, Head: "hw"}}))
	return out
}

func sfHold(b *Task) State {
	s := State{Issue: "LEG-1", Tree: "LEG-1", Generation: 1, Attests: true,
		Tasks: []Task{{ID: "a", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
			PassedHead: "h1", JoinedHead: "h1", JoinedInputs: []Input{{Key: "head:a", Head: "h1"}},
			ReadComparedKnown: true}},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true}},
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Commit: "h1", Completed: 2}}}
	if b != nil {
		s.Tasks = append(s.Tasks, *b)
		s.Runs = append(s.Runs, Run{Task: b.ID, Place: 1, Role: Implementer, Claim: "i", Entry: 2, Given: true})
		s.Rows = append(s.Rows, Row{Task: b.ID, Place: 1, Role: Implementer, Claim: "i", Commit: b.PassedHead,
			Completed: 3})
		s = withRecordedPass(s, "check-b", Input{Key: b.ID, Head: b.PassedHead})
	}
	return withRecordedPass(s, "check-a", Input{Key: "a", Head: "h1"})
}

func TestSettleFixpointTable(t *testing.T) {
	cases := []struct {
		name  string
		start State
		task  int
		state TaskState
		wait  string
	}{
		{
			name: "finish_owed",
			start: sfAfterEvent(withRecordedPass(sfPre("hu", sfRead(sfPassed(sfImplStep())), nil, nil),
				"check-t", Input{Key: "t", Head: "h"})),
			task:  2,
			state: TaskDone,
		},
		{
			name: "stale_join_unrejoined",
			start: sfAfterEvent(sfPre("hj", sfPassed(sfTestStep()), nil, []Attestation{{Task: "w", Attester: "t",
				Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt", Verdict: VerdictPass}})),
			task:  2,
			state: TaskRunning,
		},
		{
			name: "attestation_releasable",
			start: sfAfterEvent(sfPre("hu",
				Task{ID: "t", Line: []LineStep{sfTestStep()}, At: 1, State: TaskRunning, Wait: WaitAttestation,
					Needs: []string{"u"}, PassedHead: "h", JoinedHead: "h",
					JoinedInputs: []Input{{Key: "head:t", Head: "h"}, {Key: "u", Head: "hu"}, {Key: "w", Head: "hw"}}},
				[]Row{{Task: "t", Place: 1, Role: Tester, Claim: "q", Commit: "h", Verdict: VerdictFail, Completed: 3}},
				[]Attestation{{Task: "w", Attester: "t", Position: 1, Entry: 3, SourceHead: "hw", ReadHead: "rt",
					Verdict: VerdictFail}})),
			task:  2,
			state: TaskRunning,
		},
		{
			name:  "holds_removal_finish_owed",
			start: sfHold(nil),
			task:  0,
			state: TaskDone,
		},
		{
			name: "three_passes_two_tasks",
			start: sfHold(&Task{ID: "b", Line: []LineStep{sfImplStep()}, At: 1, State: TaskRunning,
				Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "hb", JoinedHead: "hb",
				JoinedInputs: []Input{{Key: "a", Head: "h1"}, {Key: "attestation:a:check-a:1", Head: "head-check-a"}, {Key: "head:b", Head: "hb"}},
				ReadCompared: []Input{{Key: "a", Head: "h1"}, {Key: "attestation:a:check-a:1", Head: "head-check-a"}}, ReadComparedKnown: true}),
			task:  1,
			state: TaskDone,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			one := &stepping{s: c.start, at: 5}
			one.settlePass()
			if got := one.s.Tasks[c.task]; got.State == c.state && got.Wait == c.wait {
				t.Fatalf("one pass of the attestations already left %s %s, wait %q; the case does not need the repeat",
					got.ID, got.State, got.Wait)
			}
			out, _ := Step(c.start, NewSettle(5))
			if got := out.Tasks[c.task]; got.State != c.state || got.Wait != c.wait {
				t.Fatalf("one settle left %s %s, wait %q; want %s, wait %q", got.ID, got.State, got.Wait, c.state, c.wait)
			}
			st := &stepping{s: c.start, at: 5}
			st.settleAttestations()
			if got := st.s.Tasks[c.task]; got.State != c.state || got.Wait != c.wait {
				t.Fatalf("one settle of the attestations left %s %s, wait %q; want %s, wait %q", got.ID, got.State, got.Wait,
					c.state, c.wait)
			}
			state, effects := st.s, slices.Clone(st.effects)
			st.settleAttestations()
			if !reflect.DeepEqual(st.s, state) || !reflect.DeepEqual(st.effects, effects) {
				t.Fatalf("a second settle of the attestations moved something: %d effects more, tasks %+v; want none",
					len(st.effects)-len(effects), st.s.Tasks)
			}
		})
	}
}
