package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The settle's last pass while a task verifies: nothing re-attests or returns while a task verifies,
// as the guard of the attestation settle's rejoin (rejoinAttester) holds for an attester, so a passed
// task the pass would return (returnsLacking: its own head's read lacks an input, or it implements
// and cannot be read) stays passed while the task that merges verifies, and is returned once nothing
// verifies. The fixtures are those of own_head_read_table_test.go and unread_return_table_test.go,
// with m beside them.

// verifyingMerger is m, which implements and merges, done at its merge and verifying while its
// issue's close waits, its own pull request merged to main, needing needs.
func verifyingMerger(needs ...string) Task {
	return Task{ID: "m", Line: ownHeadMergeLine(), At: 2, State: TaskVerifying, Needs: needs, PassedHead: "head-m",
		JoinedHead: "head-m", PullState: PullRequestMerged, PullHead: "head-m"}
}

// whileVerifying is s with m verifying after its tasks, the merger's completion owed where owed: a
// take at the retro leaves an issue so while another of its tasks is passed, since the adapter's
// ownStateAfter reads a passed task as done, and the issue keeps verifying once the merger completed,
// until its close.
func whileVerifying(s State, owed bool, needs ...string) State {
	s.Tasks = append(slices.Clone(s.Tasks), verifyingMerger(needs...))
	s.MergerOwed = owed
	return s
}

func TestVerifyingReturnsLackingTable(t *testing.T) {
	t.Parallel()
	rejoined := unreadAttesterTask()
	rejoined.State, rejoined.Wait, rejoined.Pass, rejoined.JoinAttempt = TaskRunning, WaitJoin, 1, 1
	for _, c := range []struct {
		name   string
		start  State
		task   int  // the subject's index in Tasks
		want   Task // the subject's State, At, Pass, Wait and JoinAttempt, and its whole value where whole is set
		whole  bool
		held   bool // m's verifying holds the subject: a wait it records for that verifying ("verifying") reads as none
		kinds  []EffectKind
		failed *FailedInput
	}{
		// c passed, and the read of its own head compared a@head-a and lacks it (readLacksInput).
		{name: "read_lacking_while_verifying_stays_passed", start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true, "c"),
			task: 1, want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		// The same once the merger completed: the issue still verifies, and owes no merger's completion.
		{name: "read_lacking_while_verifying_merger_completed_stays_passed",
			start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), false, "c"), task: 1,
			want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		// The same while a task that does not read c verifies: the rule is of any task verifying, as
		// rejoinAttester's is.
		{name: "read_lacking_while_another_task_verifies_stays_passed",
			start: whileVerifying(ownHeadReadPlan(ownHeadLacking, PullRequestOpen), true), task: 1,
			want: ownHeadReadC(ownHeadLacking, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		// The control: nothing verifies, so c returns to its implementation step, naming a.
		{name: "read_lacking_returns", start: ownHeadReadPlan(ownHeadLacking, PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Lacking: ownHeadCarried}},
		// c passed and cannot be read: no read of its head stands, and the generation holds no run of it
		// (unreadable).
		{name: "unreadable_while_verifying_stays_passed", start: whileVerifying(unreadNoRun(PullRequestOpen), true, "c"), task: 1,
			want: ownHeadReadC(ownHeadCarried, PullRequestOpen), whole: true, held: true, kinds: []EffectKind{}},
		// The control: nothing verifies, so c returns marked unread.
		{name: "unreadable_returns", start: unreadNoRun(PullRequestOpen), task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Unread: true}},
		// t implements nothing and cannot be read: its rejoin (rejoinsUnread, rejoinAttester) already
		// waits while m verifies.
		{name: "unreadable_attester_while_verifying_stays_passed", start: whileVerifying(unreadAttester(false), true, "t"), task: 1,
			want: unreadAttesterTask(), whole: true, held: true, kinds: []EffectKind{}},
		// The control: nothing verifies, so t is joined again.
		{name: "unreadable_attester_rejoins", start: unreadAttester(false), task: 1,
			want: rejoined, whole: true, kinds: []EffectKind{EffectJoin}},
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

// An issue that takes no agents (OutOfWorkflow: Dispatch backlog of it or of an issue above it, R36)
// stays in the workflow and its settle moves no task: a person's todo restores the same run at the
// same entry, and that todo's settle does the moves held meanwhile. Each row is a settle that moves
// a task where the issue takes agents (its control, named), here of the issue in backlog: the
// subject stands as it stood and the settle emits nothing. The faults it catches are the
// attestation settle without its backlog guard (settlePass), which takes m's merge at its gate,
// and the last pass without it (returnLacking, returnsLacking, rejoinsUnread), which returns c and
// rejoins t.
func TestABackloggedIssuesSettleMovesNothing(t *testing.T) {
	t.Parallel()
	backlogged := func(s State) State { return with(s, func(s *State) { s.OutOfWorkflow = true }) }
	for _, c := range []struct {
		name, control string
		start         State
		task          int // the subject's index in Tasks
	}{
		{name: "read_lacking_in_backlog_stays_passed", control: "TestVerifyingReturnsLackingTable/read_lacking_returns",
			start: backlogged(ownHeadReadPlan(ownHeadLacking, PullRequestOpen)), task: 1},
		{name: "unreadable_attester_in_backlog_is_not_rejoined", control: "TestVerifyingReturnsLackingTable/unreadable_attester_rejoins",
			start: backlogged(unreadAttester(false)), task: 1},
		{name: "merged_gate_in_backlog_takes_nothing", control: "TestMergedGateTable/merged_lacking_moves",
			start: backlogged(mergedGateAt(mergedGateLacking, PullRequestMerged, false, mergedGatePull(PullRequestMerged, false))), task: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			if len(effects) != 0 {
				t.Fatalf("the settle of the issue in backlog emitted %v (%+v), want nothing: it moves no task (control %s)",
					effectKindsOf(effects), effects, c.control)
			}
			if task := got.Tasks[c.task]; !reflect.DeepEqual(task, c.start.Tasks[c.task]) {
				t.Fatalf("%s after the settle of the issue in backlog is %+v, want it as it stood, %+v (control %s)",
					task.ID, task, c.start.Tasks[c.task], c.control)
			}
		})
	}
}
