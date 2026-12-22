package workflow

import (
	"slices"
	"strings"
	"testing"
)

// A pass of a step of the type implementation moves the task on only once the task's own pull
// request, as the state holds it, stands at the pass's commit, whether or not the route read
// GitHub: the record can be behind GitHub, or ahead of the route's read of it when the pull request
// moved between that read and the pass's apply, and a pull request open at another head does not
// hold the reported work. Such a pass is held and the owner is told (pull-request-missing, naming
// the head the record holds and the pass's commit): where the record is ahead, the daemon's read
// after the completion agrees with it and raises no event, so nothing else would tell anyone. The
// pull request event that brings the record to the commit moves the task on. The built-in
// implementer and a plan role of the type implementation are held alike. A pass at the head the
// record holds moves on at once.
//
// The faults it catches are the hold read only where GitHubUnread is set (its control: step.go's
// report with `r.GitHubUnread &&` put back on the case of a pull request open at another head than
// r.Commit), under which each pass moves the task on at once at the record's other head; and the
// notice kept to an unread report (its control: that case telling the owner only `if
// r.GitHubUnread`), under which the held pass tells nobody.
func TestAnImplementationPassWaitsForItsOwnPullRequestAtItsCommit(t *testing.T) {
	t.Parallel()
	coding := func(s *State) {
		s.Tasks[0].Line[1] = LineStep{Phase: StepPhase, Role: "coder", Claim: cCoder, Implements: true, Type: TypeImplementation}
		s.Runs[1] = run(2, "coder", cCoder, 1)
	}
	coded := Report{Key: "coder", Claim: cCoder, Role: "coder", Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictPass, Summary: "coded"}
	for _, tc := range []struct {
		name   string
		start  State
		report Report
	}{
		{"the built-in implementer", heldAt("h1"), implementerReport()},
		{"a plan role of the type implementation", with(heldAt("h1"), coding), coded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, effects := Step(tc.start, NewReport(200, tc.report))
			if at := held.Tasks[0].At; at != 2 {
				t.Fatalf("the pass at h2 on the pull request the state holds open at h1 moved task a to place %d, want it held at 2; effects %s",
					at, encoded(effects))
			}
			told := slices.IndexFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Kind == NoticePullRequestMissing && e.Notice.To == owner &&
					e.Notice.Task == "a" && e.Notice.Place == 2 && strings.Contains(e.Notice.Why, "h1") && strings.Contains(e.Notice.Why, "h2")
			})
			if kinds := effectKinds(effects); told < 0 || len(kinds) != 1 {
				t.Fatalf("the held pass emitted %s, want one pull-request-missing notice to the owner naming h1 and h2, and no start or refusal",
					encoded(effects))
			}
			moved, effects := Step(held, pullRequestAt(300, heldPullRequest("h2"), true))
			if at := moved.Tasks[0].At; at != 3 || !owesPlace(effects, 3) {
				t.Fatalf("the pull request event at h2 left task a at place %d with effects %s, want it moved to 3 and the step there owed",
					at, encoded(effects))
			}
		})
	}
	t.Run("a pass at the head the state holds", func(t *testing.T) {
		t.Parallel()
		moved, effects := Step(with(heldAt("h2"), coding), NewReport(200, coded))
		if at := moved.Tasks[0].At; at != 3 || !owesPlace(effects, 3) {
			t.Fatalf("the pass at h2 on the pull request the state holds open at h2 left task a at place %d with effects %s, want it moved to 3",
				at, encoded(effects))
		}
	})
}

// owesPlace says whether effects owe task a's step at place its start.
func owesPlace(effects []Effect, place int64) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == place
	})
}
