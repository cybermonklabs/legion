package workflow

import (
	"reflect"
	"testing"
)

func TestALinkedDraftDoesNotHoldTheRoundAndAnOldVoteDoesNotDecideIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linked []PullRequest
		holds  bool
	}{
		{name: "no linked pull request"},
		{name: "a linked draft", linked: []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Draft: true}}},
		{name: "an undecided open link", linked: []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}, holds: true},
		{name: "a linked legacy rejection", linked: []PullRequest{msLinkedRejected}, holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := with(reviewing(ReviewDecision{}, pull(nil)), func(s *State) { s.Linked = tc.linked })
			got, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
			if tc.holds {
				requireReviewRestart(t, got, effects)
				if d := got.Linked[0].Decision; !reflect.DeepEqual(d, ReviewDecision{}) {
					t.Errorf("the new run inherited a linked decision: %+v", d)
				}
				return
			}
			if want := movedToRetro(start, "reviewer"); !reflect.DeepEqual(got, want) {
				t.Errorf("state after completion:\n%s\nwant:\n%s", encoded(got), encoded(want))
			}
			if want := retroOwed(); !reflect.DeepEqual(effects, want) {
				t.Errorf("effects after completion:\n%s\nwant:\n%s", encoded(effects), encoded(want))
			}
		})
	}
}

func TestTheReviewCompletionDecidesOnlyTheLinkedHeadsItRead(t *testing.T) {
	t.Parallel()
	const repo = "acme/lib"
	read := []PullRead{{Repo: repo, Number: 9, Head: "l1"}}
	for _, tc := range []struct {
		name, head, verdict, decision, decidedHead string
		reads                                      []PullRead
		want                                       Phase
	}{
		{name: "approve the read head", head: "l1", reads: read, verdict: VerdictPass, decision: DecisionApproved, decidedHead: "l1", want: Retro},
		{name: "changes at the read head return the task", head: "l1", reads: read, verdict: VerdictFail, decision: DecisionChangesRequested, decidedHead: "l1", want: Implementing},
		{name: "a moved head starts another review", head: "l2", reads: read, verdict: VerdictPass, want: Reviewing},
		{name: "an unrecorded snapshot starts another review", head: "l1", verdict: VerdictPass, want: Reviewing},
		{name: "an empty snapshot starts another review when there is a link", head: "l1", reads: []PullRead{}, verdict: VerdictPass, want: Reviewing},
		{name: "an empty snapshot with no ready link passes", reads: []PullRead{}, verdict: VerdictPass, want: Retro},
		{name: "the same number and head in another repo do not count", head: "l1",
			reads: []PullRead{{Repo: "acme/other", Number: 9, Head: "l1"}}, verdict: VerdictPass, want: Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := reviewing(ReviewDecision{}, pull(nil))
			start.Runs[len(start.Runs)-1].LinkedPulls = tc.reads
			if tc.head != "" {
				start.Linked = []PullRequest{{State: PullRequestOpen, Head: tc.head, Repo: repo, Number: 9, MergeState: MergeStateClean}}
			}
			if tc.reads == nil {
				start.Linked = append(start.Linked, PullRequest{State: PullRequestOpen, Head: "other", Repo: repo, Number: 10, MergeState: MergeStateClean})
			}
			next, effects := Step(start, NewReport(200, reviewerCompletion(tc.verdict)))
			if refused := refusalOf(effects); refused != "" {
				t.Fatalf("reviewer completion was refused: %s", refused)
			}
			if got := standing(next.Tasks[0]); got != tc.want {
				t.Errorf("phase after the review = %s, want %s", got, tc.want)
			}
			if tc.want == Reviewing {
				requireReviewRestart(t, next, effects)
			}
			for _, pr := range next.Linked {
				d := pr.Decision
				if d.State != tc.decision || d.Head != tc.decidedHead || tc.decision != "" && (d.Entry != 1 || d.Review != 0 || d.Person) {
					t.Errorf("%s#%d decision = %+v, want %q at %q from the completion", pr.Repo, pr.Number, d, tc.decision, tc.decidedHead)
				}
			}
		})
	}
}

func TestAReviewRoundRejectsOnlyFromItsCompletion(t *testing.T) {
	t.Parallel()
	s := reviewStepTask(2)
	s.PullRequest = PullRequest{}
	task := s.Tasks[0]
	task.Line = append(task.Line, LineStep{Phase: Merging, Role: Merger})
	s.Runs[1].LinkedPulls = []PullRead{{Repo: "o/r", Number: 9, Head: "l1"}}
	s.Linked = []PullRequest{{
		State: PullRequestOpen, Repo: "o/r", Number: 9, Head: "l1",
		Decision: ReviewDecision{State: DecisionChangesRequested, Entry: 1, Head: "l1", Body: "linked report"},
	}}
	row := Row{Task: task.ID, Place: task.At, Role: "auditor", Completed: 50, Commit: "h2", Verdict: VerdictFail,
		Decision: ReviewDecision{State: DecisionChangesRequested, Entry: 1, Head: "h2", Body: "completion report"}}
	if r := reviewRound(s, task, row, 100); r.outcome != roundRejected || r.other != 0 || r.body != "completion report" {
		t.Errorf("rejected completion with no own pull request settled as %+v", r)
	}
	row.Verdict, row.Decision.State = VerdictPass, DecisionApproved
	if r := reviewRound(s, task, row, 100); r.outcome != roundStuck || r.other != 1 || r.cause != stuckUndecided {
		t.Errorf("approved completion with a mismatched linked verdict settled as %+v; want an undecided link", r)
	}
}
