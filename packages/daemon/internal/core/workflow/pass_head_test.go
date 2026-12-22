package workflow

import "testing"

// passHead is the head the pass of a step records. At the owner's acceptance it reads, in order,
// the accepted step's row (its commit, or a review's approved head), the task's own pull request's
// head, and, last, for a task that implements nothing, the head the task joined (LEGION,
// 2026-12-20 04:37:26Z); the acceptance's own row, the sign-off, names nothing. The joined head
// never replaces a named head: after a merge forward the reviewer approves the pull request's new
// head h2 while the task joined h1.
func TestPassHeadFallsBackOnTheJoinedHeadLast(t *testing.T) {
	t.Parallel()
	review := LineStep{Phase: Reviewing, Role: Reviewer}
	planner := LineStep{Phase: Planning, Role: Planner}
	tester := LineStep{Phase: Testing, Role: Tester}
	accept := LineStep{Phase: Accepting, Role: Architect}
	impl := LineStep{Phase: Implementing, Role: Implementer, Implements: true}
	task := func(line []LineStep, pull string) Task {
		tk := Task{ID: "b", Line: line, At: int64(len(line)), JoinedHead: "h1"}
		if pull != "" {
			tk.PullState, tk.PullHead = PullRequestOpen, pull
		}
		return tk
	}
	approved := []Row{{Task: "b", Place: 1, Role: Reviewer, Commit: "h1", Decision: ReviewDecision{State: DecisionApproved, Head: "h2"}}}
	for _, tc := range []struct {
		name string
		t    Task
		rows []Row
		want string
	}{
		{name: "the approved head of the accepted review, the pull request merged forward to it", t: task([]LineStep{review, accept}, "h2"),
			rows: approved, want: "h2"},
		{name: "the approved head of the accepted review over a pull request that moved on", t: task([]LineStep{review, accept}, "h3"),
			rows: approved, want: "h2"},
		{name: "the accepted tester's commit over the pull request's head", t: task([]LineStep{tester, accept}, "h2"),
			rows: []Row{{Task: "b", Place: 1, Role: Tester, Commit: "c1"}}, want: "c1"},
		{name: "the pull request's head where the accepted planner names no commit", t: task([]LineStep{planner, accept}, "h2"),
			rows: []Row{{Task: "b", Place: 1, Role: Planner}}, want: "h2"},
		{name: "the joined head where nothing names a head", t: task([]LineStep{planner, accept}, ""),
			rows: []Row{{Task: "b", Place: 1, Role: Planner}}, want: "h1"},
		{name: "the joined head at an acceptance that is the task's first step, with no pull request", t: task([]LineStep{accept}, ""),
			want: "h1"},
		{name: "the pull request's head at an acceptance that is the task's first step", t: task([]LineStep{accept}, "h2"), want: "h2"},
		{name: "no joined head at the acceptance of a task that implements", t: task([]LineStep{impl, accept}, ""),
			rows: []Row{{Task: "b", Place: 1, Role: Implementer}}, want: ""},
	} {
		step := tc.t.Line[tc.t.At-1]
		if got := passHead(tc.rows, tc.t, step, rowAt(tc.rows, tc.t.ID, tc.t.At, step.Role)); got != tc.want {
			t.Errorf("%s: passHead = %q, want %q", tc.name, got, tc.want)
		}
	}
	other := task([]LineStep{planner, review}, "")
	if got := passHead(nil, other, planner, Row{}); got != "" {
		t.Errorf("a step that is no acceptance: passHead = %q, want no joined head", got)
	}
}
