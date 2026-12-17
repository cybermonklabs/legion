package workflow

import (
	"reflect"
	"testing"
)

// LEGION's decisions of 2026-12-17 on the core. 06:33Z: a passed task that cannot be read because its
// place has no run in the current generation (State.Runs holds that generation's runs alone, so a
// re-admission that carries the plan leaves a task with none) returns to its implementation step
// through the ordinary start, as a passed task whose own head's read lacks an input does. 08:05Z: so
// does a task that merges, waiting for attestation at its merge's gate, its own pull request not merged
// to main; and such a passed task that implements nothing is rejoined (rejoinAttester). Each case is
// field for field the Lean theorem of the same name in Cores/Workflow/Witnesses/UnreadReturn.lean
// (infra-6532/unread-return), on Step at a Settle, over the fixtures of own_head_read_table_test.go.

// unreadNoRun is #9982's state, c's pull request in state pull, carried into a generation that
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
				JoinedHead: "h", PullState: PullRequestOpen, PullHead: "h", Line: ownHeadMergeLine()},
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

func TestUnreadReturnTable(t *testing.T) {
	t.Parallel()
	inputRunning := unreadNoRun(PullRequestOpen)
	inputRunning.Tasks[0].State = TaskRunning
	rejoined := unreadAttesterTask()
	rejoined.State, rejoined.Wait, rejoined.Pass, rejoined.JoinAttempt = TaskRunning, WaitJoin, 1, 1
	for _, c := range []struct {
		name   string
		start  State
		want   Task // the subject's (Tasks[1]) State, At, Pass and Wait, and its whole value where whole is set
		whole  bool
		kinds  []EffectKind
		failed *FailedInput
		read   *ReadInputs
		join   *Join // the join's Task, Attempt and Place
	}{
		{name: "no_run_returns", start: unreadNoRun(PullRequestOpen),
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c"}},
		{name: "run_complete_read_finishes", start: ownHeadReadPlan(ownHeadHolding, PullRequestOpen),
			want: Task{State: TaskDone, At: 1}, kinds: []EffectKind{}},
		{name: "merged_no_run_stands", start: unreadNoRun(PullRequestMerged),
			want: ownHeadReadC(ownHeadCarried, PullRequestMerged), whole: true, kinds: []EffectKind{}},
		{name: "no_run_input_running_waits", start: inputRunning,
			want: ownHeadReadC(ownHeadCarried, PullRequestOpen), whole: true, kinds: []EffectKind{}},
		{name: "gate_no_run_returns", start: unreadGate(false),
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "m", Place: 1, Input: "m", Head: "h"}},
		{name: "gate_run_unread_is_read", start: unreadGate(true),
			want: Task{State: TaskRunning, At: 1, Wait: WaitAttestation}, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}},
		{name: "attester_no_run_rejoins", start: unreadAttester(false),
			want: rejoined, whole: true, kinds: []EffectKind{EffectJoin}, join: &Join{Task: "t", Attempt: 1, Place: 1}},
		{name: "attester_run_is_read", start: unreadAttester(true),
			want: unreadAttesterTask(), whole: true, kinds: []EffectKind{EffectReadInputs},
			read: &ReadInputs{Task: "t", Attempt: 0, Position: 1, Entry: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[1]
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
				effects[0].Owe.Failed != *c.failed || !effects[0].Owe.MovedBack) {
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
