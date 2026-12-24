package workflow

import (
	"reflect"
	"testing"
)

func unreadNoRun(pull string) State {
	s := ownHeadReadPlan(ownHeadCarried, pull)
	s.Runs = nil
	return s
}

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

func unreadAttesterTask() Task {
	return Task{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true}}, At: 1,
		State: TaskPassed, Needs: []string{"a"}, PassedHead: "head-t", JoinedHead: "head-t", JoinedInputs: ownHeadCarried}
}

func unreadAttester(ran bool) State {
	s := State{Attests: true, Tasks: []Task{ownHeadReadA(), unreadAttesterTask()}}
	if ran {
		s.Runs = []Run{{Task: "t", Place: 1, Role: Tester, Claim: "tester-t", Entry: 1, Given: true}}
	}
	return s
}

func unreadGateAttester() Task {
	return Task{ID: "m", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Attests: true},
		{Phase: Merging, Role: Merger, Claim: "merger"}}, At: 1, State: TaskRunning, Wait: WaitAttestation,
		Needs: []string{"a"}, PassedHead: "head-m", JoinedHead: "head-m", JoinedInputs: ownHeadCarried,
		PullState: PullRequestOpen, PullHead: "head-m"}
}

func unreadGateAttesterState(ran bool) State {
	s := State{Attests: true, Tasks: []Task{ownHeadReadA(), unreadGateAttester()}}
	if ran {
		s.Runs = []Run{{Task: "m", Place: 1, Role: Tester, Claim: "tester-m", Entry: 1, Given: true}}
	}
	return s
}

func unreadTImpl() Task {
	return Task{ID: "t", Line: ownHeadReadStep, At: 1, State: TaskPassed, Needs: []string{"n"}, PassedHead: "head-t",
		JoinedHead: "head-t", PullState: PullRequestOpen, PullHead: "head-t"}
}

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
		task   int
		want   Task
		whole  bool
		kinds  []EffectKind
		failed *FailedInput
		read   *ReadInputs
		join   *Join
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
		{name: "gate_attester_no_run_rejoins", start: unreadGateAttesterState(false), task: 1,
			want: gateRejoined, whole: true, kinds: []EffectKind{EffectJoin}, join: &Join{Task: "m", Attempt: 1, Place: 1}},
		{name: "gate_attester_run_waits", start: unreadGateAttesterState(true), task: 1,
			want: unreadGateAttester(), whole: true, kinds: []EffectKind{}},
		{name: "no_run_transitive_input_running_waits", start: unreadThroughAttester(TaskRunning), task: 2,
			want: unreadTImpl(), whole: true, kinds: []EffectKind{}},
		{name: "no_run_transitive_input_done_returns", start: unreadThroughAttester(TaskDone), task: 2,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "t", Place: 1, Input: "t", Head: "head-t", Unread: true}},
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
