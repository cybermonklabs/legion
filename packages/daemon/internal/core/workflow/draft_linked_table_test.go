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
				notices := 0
				for _, effect := range effects {
					if effect.Kind == EffectNotice && effect.Notice.Kind == NoticeReviewStuck {
						notices++
					}
				}
				if standing(got.Tasks[0]) != Reviewing || got.Linked[0].Decision.State != tc.linked[0].Decision.State || notices != 1 {
					t.Errorf("reviewing with a ready unread link: task=%+v, link=%+v, effects=%v", got.Tasks[0], got.Linked[0], effectKinds(effects))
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
		githubReview                               bool
		want                                       Phase
	}{
		{name: "approve the read head", head: "l1", reads: read, verdict: VerdictPass, decision: DecisionApproved, decidedHead: "l1", want: Retro},
		{name: "changes at the read head return the task", head: "l1", reads: read, verdict: VerdictFail, decision: DecisionChangesRequested, decidedHead: "l1", want: Implementing},
		{name: "a moved head stays held", head: "l2", reads: read, verdict: VerdictPass, decision: DecisionApproved, decidedHead: "l1", want: Reviewing},
		{name: "a GitHub approval cannot settle an unread link", head: "l1", reads: []PullRead{}, verdict: VerdictPass, githubReview: true, want: Reviewing},
		{name: "an unrecorded snapshot holds every ready link", head: "l1", verdict: VerdictPass, want: Reviewing},
		{name: "an empty snapshot holds a ready link", head: "l1", reads: []PullRead{}, verdict: VerdictPass, want: Reviewing},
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
			if tc.githubReview {
				next, _ = Step(next, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: CauseReview,
					Review: Review{Repo: repo, Number: 9, ID: 31, State: DecisionApproved, Head: tc.head, ByApp: true,
						Claim: cReviewer, Entry: 1, Submitted: 150}}))
			}
			if got := standing(next.Tasks[0]); got != tc.want {
				t.Errorf("phase after the review = %s, want %s", got, tc.want)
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
