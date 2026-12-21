package workflow

import "testing"

// A request for changes returns a passed task off main to running (CHECK's S3OnMain finding B2 of
// 2026-12-20 23:24Z, Main's ruling). Task a passed at its review (TaskPassed), its own pull request
// open and not on main, so the round still stands for it (roundStands reads the phase of a passed
// task) and roundEvent does not skip it (it skips only a task on main whose steps passed). A
// person's request for changes then returns the work (returnWork). Before the fix the return kept
// the task's state, so a stood at an earlier place still passed: no start of the place it returned
// to would run, and the settle would read it as passed work. With the fix the return sets the task
// running at the place it returned to.
//
// Its control is the same request for changes on a task that runs at its review: it returns the
// task, which stays running, as before.
func TestARequestForChangesReturnsAPassedTaskOffMainRunning(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		state TaskState
	}{
		{name: "a passed task off main", state: TaskPassed},
		{name: "control: a running task", state: TaskRunning},
	} {
		start := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
			s.Tasks[0].State = c.state
			s.Rows[len(s.Rows)-1] = reviewedRow(DecisionApproved, "h2")
			s.PullRequest.State, s.PullRequest.Head = PullRequestOpen, "h2"
			s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestOpen, "h2"
		})
		got, effects := Step(start, abReview(start, abPerson(31, DecisionChangesRequested, "h2")))
		a := got.Tasks[0]
		if refusalOf(effects) != "" || a.At >= start.Tasks[0].At || a.State != TaskRunning {
			t.Errorf("%s: after a request for changes task a is %s at place %d (was %d), refused %q; want it returned to an earlier place and running: %v",
				c.name, a.State, a.At, start.Tasks[0].At, refusalOf(effects), effectKinds(effects))
		}
	}
}
