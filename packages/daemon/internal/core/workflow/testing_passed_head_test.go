package workflow

import "testing"

// A tester's report the check states decide passes at the head whose states were judged: where the
// report named no commit, that is the task's pull head when the report was taken (the row's
// TestedHead), and a pull head that moved since is not the passed head.
//
// The fault it catches is a pass recorded at the pull head the task stands at now (its control:
// passAttested reading the row's commit, then the current pull head, as for a verdict).
func TestAStatesPassRecordsTheJudgedHeadAsThePassedHead(t *testing.T) {
	t.Parallel()
	allYes := statesHeld("c", "c1", true, []string{"unit"}, yes("unit"))
	start := with(cWaiting(statesC(nil), 2, allYes), func(s *State) {
		s.Rows[0].Commit = ""
		s.Tasks[2].PullState, s.Tasks[2].PullHead = PullRequestOpen, "c9"
	})
	got, _ := Step(start, NewTesting(300, CauseState, TestingWait{}))
	c, ok := taskOf(got.Tasks, "c")
	if !ok {
		t.Fatal("task c is gone after the states pass")
	}
	if c.State != TaskPassed || c.PassedHead != "c1" || c.JoinedHead != "c1" {
		t.Fatalf("task c after the states pass is %s with passed head %q and joined head %q, want passed at c1, the head whose states "+
			"were judged, not c9, where its pull request stands now", c.State, c.PassedHead, c.JoinedHead)
	}
}
