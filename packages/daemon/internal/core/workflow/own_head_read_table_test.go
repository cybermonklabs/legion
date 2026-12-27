package workflow

import (
	"reflect"
	"testing"
)

var ownHeadReadStep = []LineStep{{Phase: Implementing, Role: Implementer, Claim: "impl", Implements: true, Agent: "writer"}}

func ownHeadReadA() Task {
	return Task{ID: "a", Line: ownHeadReadStep, At: 1, State: TaskDone, PassedHead: "head-a"}
}

func ownHeadReadC(inputs []Input, pull string) Task {
	return Task{ID: "c", Line: ownHeadReadStep, At: 1, State: TaskPassed, Needs: []string{"a"}, PassedHead: "head-c",
		JoinedHead: "head-c", JoinedInputs: inputs, PullState: pull, PullHead: "head-c",
		ReadCompared: ownHeadCarried, ReadComparedKnown: true}
}

func ownHeadReadPlan(inputs []Input, pull string) State {
	return State{Attests: true,
		Tasks: []Task{ownHeadReadA(), ownHeadReadC(inputs, pull)},
		Runs:  []Run{{Task: "c", Place: 1, Role: Implementer, Claim: "impl-c", Entry: 1, Given: true}},
	}
}

// withRecordedPass adds a completed checker whose plan and evidence agree on what it tested.
func withRecordedPass(s State, checker string, inputs ...Input) State {
	head := "head-" + checker
	needs := make([]string, 0, len(inputs))
	for _, input := range inputs {
		needs = append(needs, input.Key)
		s.Evidence = append(s.Evidence, Attestation{Task: input.Key, Attester: checker, Position: 1, Entry: 1,
			SourceHead: input.Head, ReadHead: head, Verdict: VerdictPass})
	}
	s.Tasks = append(s.Tasks, Task{ID: checker, At: 1, State: TaskDone, Needs: needs, PassedHead: head, JoinedHead: head,
		JoinedInputs: inputs, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: checker, Attests: true, Agent: "tester-" + checker}}})
	return s
}

func ownHeadReadAttestedPlan(inputs []Input, pull string) State {
	s := withRecordedPass(ownHeadReadPlan(inputs, pull), "check-c", Input{Key: "a", Head: "head-a"}, Input{Key: "c", Head: "head-c"})
	// This read tests the join, not whether c still needs to hear about a's pass.
	s.Told = []Told{{Kind: ToldInputHead, Key: ":0:c:a:head-a:passed:head-check-c"}}
	return s
}

var (
	ownHeadCarried = []Input{{Key: "a", Head: "head-a"}}
	ownHeadLacking = []Input{{Key: "head:c", Head: "head-c"}}
	ownHeadHolding = []Input{{Key: "a", Head: "head-a"}, {Key: "head:c", Head: "head-c"}}
	ownHeadCRead   = ReadInputs{Task: "c", Attempt: 0, Position: 1, Entry: 1}
)

func ownHeadMergeLine() []LineStep {
	return []LineStep{ownHeadReadStep[0], {Phase: Merging, Role: Merger, Claim: "merger"}}
}

func effectKindsOf(effects []Effect) []EffectKind {
	kinds := []EffectKind{}
	for _, e := range effects {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

func TestOwnHeadReadTable(t *testing.T) {
	t.Parallel()
	gateOpen := State{Attests: true,
		Tasks: []Task{
			{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, PassedHead: "h", JoinedHead: "h",
				PullState: PullRequestOpen, PullHead: "h", Line: ownHeadMergeLine()},
			{ID: "o", Line: ownHeadReadStep, At: 1, State: TaskDone},
		},
		Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1}},
		Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}},
	}
	gateLacking := State{Attests: true,
		Tasks: []Task{
			ownHeadReadA(),
			{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
				JoinedHead: "h", JoinedInputs: []Input{{Key: "head:m", Head: "h"}}, PullState: PullRequestOpen, PullHead: "h",
				ReadCompared: ownHeadCarried, ReadComparedKnown: true, Line: ownHeadMergeLine()},
		},
		Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1}},
		Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}},
	}
	dependent := ownHeadReadPlan(ownHeadLacking, PullRequestMerged)
	dependent.Tasks = append(dependent.Tasks, Task{ID: "e", Line: ownHeadReadStep, At: 1, State: TaskPassed,
		Needs: []string{"c"}, PassedHead: "head-e", JoinedHead: "head-e",
		JoinedInputs: []Input{{Key: "c", Head: "head-c"}, {Key: "head:e", Head: "head-e"}},
		PullState:    PullRequestOpen, PullHead: "head-e", ReadCompared: []Input{{Key: "c", Head: "head-c"}}, ReadComparedKnown: true})
	dependent = withRecordedPass(dependent, "check-e", Input{Key: "c", Head: "head-c"}, Input{Key: "e", Head: "head-e"})
	inputsChanged := ownHeadReadPlan(ownHeadHolding, PullRequestOpen)
	inputsChanged.Tasks[0].PassedHead = "head-a2"
	attestationAdded := ownHeadReadPlan(ownHeadHolding, PullRequestOpen)
	attestationAdded.Tasks = append(attestationAdded.Tasks, Task{
		ID: "x", Needs: []string{"a"}, At: 1, State: TaskDone,
		Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "test-x", Attests: true, Agent: "tester-x"}},
	})
	attestationAdded.Evidence = []Attestation{{Task: "a", Attester: "x", Position: 1, Entry: 1, SourceHead: "head-a",
		ReadHead: "r1", Verdict: VerdictPass}}
	ownHeadBoth := []Input{{Key: "a", Head: "head-a"}, {Key: "b", Head: "head-b"}}
	lackingBoth := ownHeadReadPlan(ownHeadLacking, PullRequestOpen)
	b := ownHeadReadA()
	b.ID, b.PassedHead = "b", "head-b"
	cBoth := lackingBoth.Tasks[1]
	cBoth.Needs, cBoth.ReadCompared = []string{"a", "b"}, ownHeadBoth
	lackingBoth.Tasks = []Task{lackingBoth.Tasks[0], b, cBoth}
	for _, c := range []struct {
		name   string
		start  State
		task   int
		want   Task
		whole  bool
		inputs bool
		kinds  []EffectKind
		read   *ReadInputs
		failed *FailedInput
		also   func(t *testing.T, got State)
	}{
		{name: "merged_head_is_read", start: ownHeadReadAttestedPlan(ownHeadCarried, PullRequestMerged), task: 1,
			want: Task{State: TaskPassed, At: 1, JoinedInputs: ownHeadCarried}, inputs: true,
			kinds: []EffectKind{EffectReadInputs}, read: &ownHeadCRead},
		{name: "read_lacking_input_keeps_passed", start: ownHeadReadAttestedPlan(ownHeadLacking, PullRequestMerged), task: 1,
			want: Task{State: TaskPassed, At: 1, JoinedInputs: ownHeadLacking}, inputs: true, kinds: []EffectKind{}},
		{name: "read_holding_input_finishes", start: ownHeadReadAttestedPlan(ownHeadHolding, PullRequestMerged), task: 1,
			want: Task{State: TaskDone, At: 1, JoinedInputs: ownHeadHolding}, inputs: true, kinds: []EffectKind{}},
		{name: "open_head_unread_is_read", start: ownHeadReadAttestedPlan(ownHeadCarried, PullRequestOpen), task: 1,
			want: Task{State: TaskPassed, At: 1}, kinds: []EffectKind{EffectReadInputs}, read: &ownHeadCRead},
		{name: "merge_gate_waits_for_read", start: gateOpen, task: 0,
			want: Task{State: TaskRunning, At: 1, Wait: WaitAttestation}, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}},
		{name: "read_lacking_input_returns", start: ownHeadReadAttestedPlan(ownHeadLacking, PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Lacking: ownHeadCarried}},
		{name: "merged_outside_holds_no_dependent", start: dependent, task: 2,
			want: Task{State: TaskDone, At: 1}, kinds: []EffectKind{},
			also: func(t *testing.T, got State) {
				if c := got.Tasks[1]; c.State != TaskPassed || c.Pass != 0 {
					t.Errorf("c, which stands as on main, is %s with Pass %d; want it passed and not returned", c.State, c.Pass)
				}
			}},
		{name: "merge_gate_lacking_returns", start: gateLacking, task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "m", Place: 1, Input: "m", Head: "h", Lacking: ownHeadCarried}},
		{name: "inputs_changed_is_read_again", start: inputsChanged, task: 1,
			want: ownHeadReadC(ownHeadHolding, PullRequestOpen), whole: true,
			kinds: []EffectKind{EffectReadInputs}, read: &ownHeadCRead},
		{name: "attestation_added_is_read_again", start: attestationAdded, task: 1,
			want: ownHeadReadC(ownHeadHolding, PullRequestOpen), whole: true,
			kinds: []EffectKind{EffectTell, EffectReadInputs}, read: &ownHeadCRead},
		{name: "inputs_unchanged_read_stands", start: ownHeadReadAttestedPlan(ownHeadHolding, PullRequestOpen), task: 1,
			want: Task{State: TaskDone, At: 1}, kinds: []EffectKind{}},
		{name: "lacking_start_names_inputs", start: lackingBoth, task: 2,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Lacking: ownHeadBoth}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[c.task]
			if c.whole && !reflect.DeepEqual(task, c.want) {
				t.Errorf("task %s after the settle is %+v, want %+v", task.ID, task, c.want)
			}
			if task.State != c.want.State || task.At != c.want.At || task.Pass != c.want.Pass || task.Wait != c.want.Wait ||
				c.inputs && !reflect.DeepEqual(task.JoinedInputs, c.want.JoinedInputs) {
				t.Errorf("task %s after the settle: state %s, at %d, pass %d, wait %q, joined inputs %v; want %s, %d, %d, %q, %v",
					task.ID, task.State, task.At, task.Pass, task.Wait, task.JoinedInputs,
					c.want.State, c.want.At, c.want.Pass, c.want.Wait, c.want.JoinedInputs)
			}
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the settle emitted %v, want %v", kinds, c.kinds)
			}
			if c.read != nil && effects[len(effects)-1].Inputs != *c.read {
				t.Errorf("the settle asked the read %+v, want %+v", effects[len(effects)-1].Inputs, *c.read)
			}
			if c.failed != nil && (!reflect.DeepEqual(effects[0].Owe.Failed, *c.failed) || !effects[0].Owe.MovedBack) {
				t.Errorf("the return owed %+v moved back %v, want %+v moved back", effects[0].Owe.Failed,
					effects[0].Owe.MovedBack, *c.failed)
			}
			if c.also != nil {
				c.also(t, got)
			}
		})
	}
}
