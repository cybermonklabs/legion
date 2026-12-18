package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// startsAfterMerge is an attesting plan in which a merges by itself and waits at its merge's gate
// after its implementation passed at a1, its passed head recorded as every gate's is; c needs a and
// does not attest it; d needs a and attests it (its one step reviews). c and d wait for their needs:
// running at place 0, as the loader reads a task the record holds waiting (record.TaskWaiting).
// onMain says whether a's work is on main.
func startsAfterMerge(onMain bool) State {
	a := Task{ID: "a", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true}, {Phase: Merging, Role: Merger, Claim: cMerger}},
		At: 1, State: TaskRunning, Wait: WaitAttestation, PassedHead: "a1", JoinedHead: "a1", PullState: PullRequestOpen, PullHead: "a1"}
	if onMain {
		a.PullState = PullRequestMerged
	}
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		Tasks: []Task{
			a,
			{ID: "c", Needs: []string{"a"}, State: TaskRunning,
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplB, Implements: true}, {Phase: Merging, Role: Merger, Claim: cMerger}}},
			{ID: "d", Needs: []string{"a"}, State: TaskRunning,
				Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}},
		},
		Runs:       []Run{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true}},
		Rows:       []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Commit: "a1", Verdict: VerdictPass, Completed: 50}},
		LastEffect: 10,
	}
}

// startedTasks is the task of each start_task among effects, in order.
func startedTasks(effects []Effect) []string {
	var started []string
	for _, f := range effects {
		if f.Kind == EffectStartTask {
			started = append(started, f.Step.Task)
		}
	}
	return started
}

// The core starts a task that waits for its needs (R7; LEGION's rule of 2026-12-17 23:11Z, item 2;
// CHECK's witness start_after_input_merge): a settle asks the runner to prepare each task that may
// start (start_task) and puts it at its first place waiting for the join of its needs, whose end
// starts its step, as the engine's start of a task with needs does (moveTask, joinsNeeds). With a at
// its merge's gate, its last step passed, d, which attests a, starts and c, which needs a's work and
// does not attest it, waits at place 0; once a's work is on main, c starts. A first start is a
// start, not a return (LEGION's decision with CHECK, 2026-12-18 15:28Z, and CHECK's agreement of
// 16:53Z): d's join is its first, asked with no reason, its Pass stays 0, and no step is owed it.
//
// The faults, on this loaded state: at #10082's head 3e5132c7 the settle leaves d at place 0 and
// asks no start_task, the engine alone deciding the start (measured 2026-12-18: d at 0, Pass 0, one
// read_attestations); and on this branch before the guard, where a task at its merge's gate is an
// input passed (inputPassed) so d's join is ready, the first rejoin clause read d, running at place
// 0 with no wait and a join not current, as an idle attester and rejoined it: d at place 1 waiting
// for its join, Pass 1, its join asked with the rejoin's reason, and no start_task.
func TestATaskThatNeedsATaskThatMergesByItselfStartsOnceThatMergeIsOnMain(t *testing.T) {
	t.Parallel()
	gate, effects := Step(startsAfterMerge(false), NewSettle(100))
	c, _ := taskOf(gate.Tasks, "c")
	d, _ := taskOf(gate.Tasks, "d")
	if started := startedTasks(effects); !slices.Equal(started, []string{"d"}) || c.At != 0 || d.At != 1 {
		t.Fatalf("with a at its merge's gate the settle started %q, c at place %d, d at place %d; want d alone started, c at 0 and d at 1; effects = %+v",
			started, c.At, d.At, effects)
	}
	want := Join{Task: "d", Attempt: 1, Role: Reviewer, Place: 1, Phase: Reviewing, From: Admitted}
	joins := slices.DeleteFunc(slices.Clone(effects), func(f Effect) bool { return f.Kind != EffectJoin || f.Join.Task != "d" })
	owed := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask && f.Owe.Task == "d" })
	if len(joins) != 1 || joins[0].Join != want || owed || d.Wait != WaitJoin || d.JoinAttempt != 1 || d.Pass != 0 {
		t.Fatalf("d's first start asked the joins %+v and owed a step %v, d waiting %q at attempt %d, Pass %d; want one join %+v, no step owed, d waiting for its join at attempt 1 with Pass 0; effects = %+v",
			joins, owed, d.Wait, d.JoinAttempt, d.Pass, want, effects)
	}
	merged, effects := Step(startsAfterMerge(true), NewSettle(100))
	c, _ = taskOf(merged.Tasks, "c")
	if started := startedTasks(effects); !slices.Contains(started, "c") || c.At != 1 {
		t.Fatalf("with a's work on main the settle started %q, c at place %d; want c started at place 1; effects = %+v", started, c.At, effects)
	}
}

// A core start withdraws every start still owed to the task it starts, as rejoinAttester does, so
// that an agent has one live start at a time (CHECK's StartAgentSettle.startReady_keeps, 2026-12-18
// 17:01Z): with a start of d owed (a state the daemon never writes, since a task before its first
// step is owed no start, but the copy's fuzz comparison reaches), the settle's effects on d are, in
// order, its start_task, the moot of that start as superseded, and its join; and d is owed nothing.
//
// The fault is a start that keeps d's owed start beside the join that starts its step: two live
// starts of d's reviewer.
func TestACoreStartWithdrawsTheStartsStillOwedToItsTask(t *testing.T) {
	t.Parallel()
	s := startsAfterMerge(false)
	s.Owed = []Owed{{Effect: 7, Task: "d", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 1}}
	got, effects := Step(s, NewSettle(100))
	var order []EffectKind
	for _, f := range effects {
		switch {
		case f.Kind == EffectStartTask && f.Step.Task == "d", f.Kind == EffectJoin && f.Join.Task == "d":
			order = append(order, f.Kind)
		case f.Kind == EffectMoot && f.Moot.By == core.EntrySuperseded:
			order = append(order, f.Kind)
		}
	}
	if want := []EffectKind{EffectStartTask, EffectMoot, EffectJoin}; !slices.Equal(order, want) {
		t.Fatalf("d's start emitted %q, want %q: its owed start withdrawn between start_task and join; effects = %+v", order, want, effects)
	}
	if slices.ContainsFunc(got.Owed, func(o Owed) bool { return o.Task == "d" }) {
		t.Fatalf("d is still owed %+v after its start; want nothing owed: one live start per agent", got.Owed)
	}
}

// A start of a task that ran before is a move back (CHECK's answer of 2026-12-18 18:18Z, item 5): a
// stopped task with needs that a later version starts again waits at place 0 with its Pass raised by
// that restart, and the core's start asks its join moved back, so the step's entry records the move
// back as main records a restart's; a task that never ran asks it not moved back.
//
// The fault is a join that cannot say it: every start of a waiting task then reads as a first start,
// and a restart's worker is not told its work is asked again.
func TestACoreStartOfATaskThatRanBeforeIsAMoveBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pass  int64
		moved bool
	}{
		{name: "a first start", pass: 0},
		{name: "a start again after a restart", pass: 1, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startsAfterMerge(false)
			ti, _ := taskIndex(s.Tasks, "d")
			s.Tasks[ti].Pass = tc.pass
			_, effects := Step(s, NewSettle(100))
			i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin && f.Join.Task == "d" })
			if i < 0 || effects[i].Join.MovedBack != tc.moved {
				t.Fatalf("d's join with Pass %d = %+v, want one moved back %t; effects = %+v", tc.pass, effects[max(i, 0)], tc.moved, effects)
			}
		})
	}
}
