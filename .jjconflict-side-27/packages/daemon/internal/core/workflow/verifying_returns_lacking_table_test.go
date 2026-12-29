package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func verifyingMerger(needs ...string) Task {
	return Task{ID: "m", Line: ownHeadMergeLine(), At: 2, State: TaskVerifying, Needs: needs, PassedHead: "head-m",
		JoinedHead: "head-m", PullState: PullRequestMerged, PullHead: "head-m"}
}

func whileVerifying(s State, owed bool, needs ...string) State {
	s.Tasks = append(slices.Clone(s.Tasks), verifyingMerger(needs...))
	s.MergerOwed = owed
	return s
}

func TestVerifyingReturnsLackingTable(t *testing.T) {
	t.Parallel()
	rejoined := unreadAttesterTask()
	rejoined.State, rejoined.JoinedHead, rejoined.Pass, rejoined.JoinAttempt = TaskRunning, "", 1, 1
	for _, c := range []struct {
		name   string
		start  State
		task   int
		want   Task
		whole  bool
		held   bool
		kinds  []EffectKind
		failed *FailedInput
	}{
		{name: "read_lacking_while_verifying_stays_passed", start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true, "c"),
			task: 1, want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		{name: "read_lacking_while_verifying_merger_completed_stays_passed",
			start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), false, "c"), task: 1,
			want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		{name: "read_lacking_while_another_task_verifies_stays_passed",
			start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true), task: 1,
			want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		{name: "read_lacking_returns", start: ownHeadReadPlan(ownHeadLacking, PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Lacking: ownHeadCarried}},
		{name: "unreadable_while_verifying_stays_passed", start: whileVerifying(unreadNoRun(PullRequestOpen), true, "c"), task: 1,
			want: ownHeadReadC(ownHeadCarried, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		{name: "unreadable_returns", start: unreadNoRun(PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Unread: true}},
		{name: "unreadable_attester_while_verifying_stays_passed", start: whileVerifying(unreadAttester(false), true, "t"), task: 1,
			want: unreadAttesterTask(), whole: true, held: true, kinds: []EffectKind{}},
		{name: "unreadable_attester_rejoins", start: unreadAttester(false), task: 1,
			want: rejoined, whole: true, kinds: []EffectKind{EffectStartCarriedTask}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			last := len(c.start.Tasks) - 1
			merger := c.start.Tasks[last]
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[c.task]
			if c.held && task.Wait == "verifying" {
				task.Wait = ""
			}
			if c.whole && !reflect.DeepEqual(task, c.want) {
				t.Errorf("%s after the settle is %+v, want %+v", task.ID, task, c.want)
			}
			if task.State != c.want.State || task.At != c.want.At || task.Pass != c.want.Pass || task.Wait != c.want.Wait ||
				task.JoinAttempt != c.want.JoinAttempt {
				t.Errorf("%s after the settle: state %s, at %d, pass %d, wait %q, join attempt %d; want %s, %d, %d, %q, %d", task.ID,
					task.State, task.At, task.Pass, task.Wait, task.JoinAttempt, c.want.State, c.want.At, c.want.Pass, c.want.Wait,
					c.want.JoinAttempt)
			}
			if merger.State == TaskVerifying && !reflect.DeepEqual(got.Tasks[last], merger) {
				t.Errorf("m after the settle is %+v, want it still verifying as it was, %+v", got.Tasks[last], merger)
			}
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the settle emitted %v (%+v), want %v", kinds, effects, c.kinds)
			}
			if c.failed != nil && (effects[0].Owe.Task != c.failed.Task || effects[0].Owe.Place != 1 ||
				!reflect.DeepEqual(effects[0].Owe.Failed, *c.failed) || !effects[0].Owe.MovedBack) {
				t.Errorf("the return owed task %s at %d, failed %+v, moved back %v; want %s at 1, %+v, moved back",
					effects[0].Owe.Task, effects[0].Owe.Place, effects[0].Owe.Failed, effects[0].Owe.MovedBack,
					c.failed.Task, *c.failed)
			}
		})
	}
}
