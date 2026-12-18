package workflow

import (
	"slices"
	"testing"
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
// start (start_task) and enters its first place. With a at its merge's gate, its last step passed,
// d, which attests a, starts and c, which needs a's work and does not attest it, waits at place 0;
// once a's work is on main, c starts. A first start is a start, not a return (LEGION's decision with
// CHECK, 2026-12-18 15:28Z; the copy's Faults/FirstStartRejoin): d's Pass stays 0 and no join of it
// carries the rejoin's reason.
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
	rejoined := slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectJoin && f.Join.Task == "d" && f.Join.Reason == rejoinReason
	})
	if d.Pass != 0 || rejoined {
		t.Fatalf("d's first start booked Pass %d and a join with the rejoin's reason %v; want Pass 0 and no rejoin: a first start is a start; effects = %+v",
			d.Pass, rejoined, effects)
	}
	merged, effects := Step(startsAfterMerge(true), NewSettle(100))
	c, _ = taskOf(merged.Tasks, "c")
	if started := startedTasks(effects); !slices.Contains(started, "c") || c.At != 1 {
		t.Fatalf("with a's work on main the settle started %q, c at place %d; want c started at place 1; effects = %+v", started, c.At, effects)
	}
}
