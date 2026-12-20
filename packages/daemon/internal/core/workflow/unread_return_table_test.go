package workflow

import (
	"reflect"
	"testing"
)

// The unread-return rules of the core: a passed task that cannot be read because its place has no
// run in the current generation (State.Runs holds that generation's runs alone, so a re-admission
// that carries the plan leaves a task with none) returns to its implementation step through the
// ordinary start, as a passed task whose own head's read lacks an input does; so does a task that
// merges, waiting for attestation at its merge's gate, its own pull request not merged to main; and
// such a task that implements nothing, passed or at its gate, is rejoined (rejoinAttester). Each
// case is field for field the Lean theorem of the same name in
// Cores/Workflow/Witnesses/UnreadReturn.lean, on Step at a Settle, over the fixtures of
// own_head_read_table_test.go; the cases of rows 10, 8b and 5 of Main9982.lean are those of
// Cores/Workflow/Witnesses/Main9982.lean.

// unreadNoRun is Main9982.lean's state, c's pull request in state pull, carried into a generation that
// holds no run of c.
func unreadNoRun(pull string) State {
	s := ownHeadReadPlan(ownHeadCarried, pull)
	s.Runs = nil
	return s
}

// unreadGate: a is done at head-a; m merges, needs a, and waits for attestation at the merge's gate,
// its implementer's row completed, its pull request open at h, no read of h; with m's run where ran.
func unreadGate(ran bool) State {
	s := State{Attests: true,
		Tasks: []Task{
			ownHeadReadA(),
			{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
				JoinedHead: "h", PullState: PullRequestOpen, PullHead: "h", Line: ownHeadMergeLine(),
				ReadCompared: ownHeadCarried, ReadComparedKnown: true},
		},
		Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1}},
	}
	if ran {
		s.Runs = []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}}
	}
	return s
}

// unreadAttesterTask: t implements nothing, attests at its one place, needs a, and passed at head-t
// with its join's input a@head-a and no read of head-t.
func unreadAttesterTask() Task {
	return Task{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true}}, At: 1,
		State: TaskPassed, Needs: []string{"a"}, PassedHead: "head-t", JoinedHead: "head-t", JoinedInputs: ownHeadCarried}
}

// unreadAttester: a done and t passed; with t's run where ran.
func unreadAttester(ran bool) State {
	s := State{Attests: true, Tasks: []Task{ownHeadReadA(), unreadAttesterTask()}}
	if ran {
		s.Runs = []Run{{Task: "t", Place: 1, Role: Tester, Claim: "tester-t", Entry: 1, Given: true}}
	}
	return s
}

// unreadGateAttester: m implements nothing (its tester attests a, then it merges) and waits for
// attestation at place 1, its gate, its pull request open, with no read of its head.
func unreadGateAttester() Task {
	return Task{ID: "m", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true},
		{Phase: Merging, Role: Merger, Claim: "merger"}}, At: 1, State: TaskRunning, Wait: WaitAttestation,
		Needs: []string{"a"}, PassedHead: "head-m", JoinedHead: "head-m", JoinedInputs: ownHeadCarried,
		PullState: PullRequestOpen, PullHead: "head-m"}
}

// unreadGateAttesterState: a done and m at its gate; with m's tester's run where ran.
func unreadGateAttesterState(ran bool) State {
	s := State{Attests: true, Tasks: []Task{ownHeadReadA(), unreadGateAttester()}}
	if ran {
		s.Runs = []Run{{Task: "m", Place: 1, Role: Tester, Claim: "tester-m", Entry: 1, Given: true}}
	}
	return s
}

// unreadGateAttesterTested is unreadGateAttesterState with m's run and its tester's row completed, a
// pass of a: m's work at its gate stands.
func unreadGateAttesterTested() State {
	s := unreadGateAttesterState(true)
	s.Rows = []Row{{Task: "m", Place: 1, Role: Tester, Claim: "tester-m", Commit: "head-m", Verdict: VerdictPass, Completed: 1}}
	return s
}

// unreadTImpl: t implements, needs n, and passed at head-t with no read of it.
func unreadTImpl() Task {
	return Task{ID: "t", Line: ownHeadReadStep, At: 1, State: TaskPassed, Needs: []string{"n"}, PassedHead: "head-t",
		JoinedHead: "head-t", PullState: PullRequestOpen, PullHead: "head-t"}
}

// unreadThroughAttester: i, which implements, in state; n, which implements nothing (a tester), done and
// needing i; and t passed, in a generation that holds no run of t.
func unreadThroughAttester(state TaskState) State {
	return State{Attests: true, Tasks: []Task{
		{ID: "i", Line: ownHeadReadStep, At: 1, State: state, PassedHead: "head-i"},
		{ID: "n", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true}}, At: 1, State: TaskDone,
			Needs: []string{"i"}, PassedHead: "head-n"},
		unreadTImpl()}}
}

func TestUnreadReturnTable(t *testing.T) {
	t.Parallel()
	inputRunning := unreadNoRun(PullRequestOpen)
	inputRunning.Tasks[0].State = TaskRunning
	rejoined := unreadAttesterTask()
	rejoined.State, rejoined.Wait, rejoined.Pass, rejoined.JoinAttempt = TaskRunning, WaitJoin, 1, 1
	gateRejoined := unreadGateAttester()
	gateRejoined.Wait, gateRejoined.Pass, gateRejoined.JoinAttempt = WaitJoin, 1, 1
	for _, c := range []struct {
		name   string
		start  State
		task   int  // the subject's index in Tasks
		want   Task // the subject's State, At, Pass and Wait, and its whole value where whole is set
		whole  bool
		kinds  []EffectKind
		failed *FailedInput
		read   *ReadInputs
		join   *Join // the join's Task, Attempt and Place
	}{
		{name: "no_run_returns", start: unreadNoRun(PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Unread: true}},
		{name: "run_complete_read_finishes", start: ownHeadReadPlan(ownHeadHolding, PullRequestOpen), task: 1,
			want: Task{State: TaskDone, At: 1}, kinds: []EffectKind{}},
		{name: "merged_no_run_stands", start: unreadNoRun(PullRequestMerged), task: 1,
			want: ownHeadReadC(ownHeadCarried, PullRequestMerged), whole: true, kinds: []EffectKind{}},
		{name: "no_run_input_running_waits", start: inputRunning, task: 1,
			want: ownHeadReadC(ownHeadCarried, PullRequestOpen), whole: true, kinds: []EffectKind{}},
		{name: "gate_no_run_returns", start: unreadGate(false), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "m", Place: 1, Input: "m", Head: "h", Unread: true}},
		{name: "gate_run_unread_is_read", start: unreadGate(true), task: 1,
			want: Task{State: TaskRunning, At: 1, Wait: WaitAttestation}, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}},
		{name: "attester_no_run_rejoins", start: unreadAttester(false), task: 1,
			want: rejoined, whole: true, kinds: []EffectKind{EffectJoin}, join: &Join{Task: "t", Attempt: 1, Place: 1}},
		{name: "attester_run_is_read", start: unreadAttester(true), task: 1,
			want: unreadAttesterTask(), whole: true, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "t", Attempt: 0, Position: 1, Entry: 1}},
		// Row 10 of Main9982.lean: m implements nothing and waits at its merge's gate, with no read and no
		// run: the settle joins m again, at its attesting place, waiting for the join of attempt 1.
		{name: "gate_attester_no_run_rejoins", start: unreadGateAttesterState(false), task: 1,
			want: gateRejoined, whole: true, kinds: []EffectKind{EffectJoin}, join: &Join{Task: "m", Attempt: 1, Place: 1}},
		// m's run, and no row at its tester: m's work at its gate does not stand, so the settle joins m
		// again, as with no run.
		{name: "gate_attester_run_unstood_rejoins", start: unreadGateAttesterState(true), task: 1,
			want: gateRejoined, whole: true, kinds: []EffectKind{EffectJoin}, join: &Join{Task: "m", Attempt: 1, Place: 1}},
		// The control: the same with its tester's row completed: m's work stands, so m keeps waiting at
		// its gate, and the read of its head is asked.
		{name: "gate_attester_tested_waits", start: unreadGateAttesterTested(), task: 1,
			want: unreadGateAttester(), whole: true, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}},
		// Row 8b: t needs n, done, which needs i, which runs again: t's join is not ready, so no read could be
		// asked yet, and the settle leaves t as it was.
		{name: "no_run_transitive_input_running_waits", start: unreadThroughAttester(TaskRunning), task: 2,
			want: unreadTImpl(), whole: true, kinds: []EffectKind{}},
		// The control: i done: t cannot be read, and returns.
		{name: "no_run_transitive_input_done_returns", start: unreadThroughAttester(TaskDone), task: 2,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "t", Place: 1, Input: "t", Head: "head-t", Unread: true}},
		// Row 5: a task no read can serve returns marked as having no run in this generation, and names no
		// lacking input.
		{name: "unread_start_says_no_run", start: unreadNoRun(PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Unread: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[c.task]
			if c.whole && !reflect.DeepEqual(task, c.want) {
				t.Errorf("%s after the settle is %+v, want %+v", task.ID, task, c.want)
			}
			if task.State != c.want.State || task.At != c.want.At || task.Pass != c.want.Pass || task.Wait != c.want.Wait {
				t.Errorf("%s after the settle: state %s, at %d, pass %d, wait %q; want %s, %d, %d, %q", task.ID,
					task.State, task.At, task.Pass, task.Wait, c.want.State, c.want.At, c.want.Pass, c.want.Wait)
			}
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the settle emitted %v, want %v", kinds, c.kinds)
			}
			if c.failed != nil && (effects[0].Owe.Task != c.failed.Task || effects[0].Owe.Place != 1 ||
				!reflect.DeepEqual(effects[0].Owe.Failed, *c.failed) || !effects[0].Owe.MovedBack) {
				t.Errorf("the return owed task %s at %d, failed %+v, moved back %v; want %s at 1, %+v, moved back",
					effects[0].Owe.Task, effects[0].Owe.Place, effects[0].Owe.Failed, effects[0].Owe.MovedBack,
					c.failed.Task, *c.failed)
			}
			if c.read != nil && effects[0].Inputs != *c.read {
				t.Errorf("the settle asked the read %+v, want %+v", effects[0].Inputs, *c.read)
			}
			if c.join != nil {
				if j := effects[0].Join; j.Task != c.join.Task || j.Attempt != c.join.Attempt || j.Place != c.join.Place {
					t.Errorf("the settle asked the join of %s at attempt %d, place %d; want %s, %d, %d", j.Task, j.Attempt,
						j.Place, c.join.Task, c.join.Attempt, c.join.Place)
				}
			}
		})
	}
}
