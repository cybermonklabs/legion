package workflow

import (
	"reflect"
	"testing"
)

func TestLinkedPullRequestsDoNotDecideTheReviewRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linked []PullRequest
	}{
		{name: "no linked pull request"},
		{name: "a linked draft", linked: []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Draft: true}}},
		{name: "an undecided open link", linked: []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9}}},
		{name: "a linked legacy rejection", linked: []PullRequest{msLinkedRejected}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := with(reviewing(ReviewDecision{}, pull(nil)), func(s *State) { s.Linked = tc.linked })
			got, effects := Step(start, NewReport(200, reviewerCompletion(VerdictPass)))
			if want := movedToRetro(start, "reviewer"); !reflect.DeepEqual(got, want) {
				t.Errorf("state after completion:\n%s\nwant:\n%s", encoded(got), encoded(want))
			}
			if want := retroOwed(); !reflect.DeepEqual(effects, want) {
				t.Errorf("effects after completion:\n%s\nwant:\n%s", encoded(effects), encoded(want))
			}
		})
	}
}
