package workflow

import "testing"

// independentPassState builds a merge of one implementation, a, written by the agent "ai". The
// attesting steps named in attesters each carry one pass of a at its passed head.
func independentPassState(attests bool, attesters ...string) (State, Task) {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "ai"}
	a := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskDone, PassedHead: "ha"}
	s := State{Attests: true, Tasks: []Task{a}}
	b := Task{ID: "b", Needs: []string{"a"}, At: 1, State: TaskRunning,
		Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: attests, Agent: attesters[0]},
			{Phase: Merging, Role: Merger, Claim: "m"}}}
	s.Tasks = append(s.Tasks, b)
	for i, agent := range attesters[1:] {
		id := string(rune('t' + i))
		s.Tasks = append(s.Tasks, Task{ID: id, Needs: []string{"a"}, At: 1, State: TaskRunning,
			Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "t", Attests: attests, Agent: agent}}})
		s.Evidence = append(s.Evidence, Attestation{Task: "a", Attester: id, Position: 1, SourceHead: "ha", ReadHead: "ha", Verdict: VerdictPass})
	}
	s.Evidence = append(s.Evidence, Attestation{Task: "a", Attester: "b", Position: 1, SourceHead: "ha", ReadHead: "ha", Verdict: VerdictPass})
	return s, b
}

// TestAMergeAsksAnIndependentPassOfEachImplementationItCarries reads the term the merge decision
// added: a pass of the work from an agent that wrote none of it. The case that matters most is the
// third: an author's own pass beside a standing independent one asks for no second reviewer.
func TestAMergeAsksAnIndependentPassOfEachImplementationItCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		attests   bool
		attesters []string
		want      bool
	}{
		{name: "the only pass is the author's own", attests: true, attesters: []string{"ai"}},
		{name: "the only pass is another agent's", attests: true, attesters: []string{"reviewer-1"}, want: true},
		{name: "the author's pass beside a standing independent pass", attests: true, attesters: []string{"ai", "tester-1"}, want: true},
		{name: "two passes, both of them the author's", attests: true, attesters: []string{"ai", "ai"}},
		{name: "the attester's agent is not named", attests: true, attesters: []string{""}, want: true},
		{name: "no step of the plan attests the work", attesters: []string{"ai"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, b := independentPassState(tc.attests, tc.attesters...)
			if got := independentlyAttested(s, b); got != tc.want {
				t.Errorf("the merge of b over a, written by %q and passed by %v, reads independently attested %t; want %t",
					"ai", tc.attesters, got, tc.want)
			}
		})
	}
}

// TestAnAuthorIsReadFromTheAgentsOfItsImplementingSteps holds the field authorship is counted from:
// the agent of an implementing step, not the role it runs as and not a step that only prepares.
func TestAnAuthorIsReadFromTheAgentsOfItsImplementingSteps(t *testing.T) {
	t.Parallel()
	prepares := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "p", Agent: "prep-1", ReviewPreparesForLaterReview: true}
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "ai"}
	tasks := []Task{{ID: "a", Line: []LineStep{prepares, impl}, At: 2, State: TaskDone, PassedHead: "ha"}}
	if got := taskAuthors(tasks, "a"); len(got) != 1 || got[0] != "ai" {
		t.Errorf("the authors of a = %v, want the agent of its implementing step alone: preparing a branch writes none of it", got)
	}
	s := State{Attests: true, Tasks: tasks}
	if got := attestingAgent(s.Tasks, Attestation{Task: "a", Attester: "a", Position: 1}); got != "prep-1" {
		t.Errorf("the attesting agent of a pass at place 1 = %q, want the agent of that step, %q", got, "prep-1")
	}
}
