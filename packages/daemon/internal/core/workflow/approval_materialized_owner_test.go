package workflow

import (
	"slices"
	"testing"
)

func TestALegacyCarryNeverRerunsAnOwnerAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		owner, beforeMerge bool
	}{
		{name: "its only review place is the owner", owner: true},
		{name: "its only review place is the owner when the head moves before the merge", owner: true, beforeMerge: true},
		{name: "its reviewer can rerun"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := State{Issue: issueKey, Generation: 3, Owner: owner,
				Tasks: []Task{{ID: "a", At: 2, State: TaskRunning, Line: []LineStep{
					{Phase: Reviewing, Type: TypeReview, Role: Reviewer, Claim: cReviewer, Owner: tc.owner},
					{Phase: Merging, Role: Merger, Claim: cMerger},
				}}},
				PullRequest: abGitHub("h2"),
			}
			mergeAt := int64(2)
			if tc.beforeMerge {
				start.Tasks[0].Line = slices.Insert(start.Tasks[0].Line, 1, LineStep{Phase: Retro, Role: Implementer, Claim: cImplementer})
				start.Runs = []Run{run(2, Implementer, cImplementer, 2)}
				start.PullRequest = abYes("h2")
				mergeAt = 3
			}
			event := abChange(abGitHub("h3"), "synchronize", false)
			next, effects := Step(start, event)
			if tc.beforeMerge {
				report := retroReport(4, "reviewed the plan")
				report.Commit = "h3"
				next, effects = Step(next, NewReport(400, report))
			}
			got := next.Tasks[0]
			if next.PullRequest.Head != "h3" || next.PullRequest.Approval.Yes || next.PullRequest.MergerTold != "hold@h3" ||
				next.PullRequest.ResetWhy == "" || got.At != mergeAt || got.State != TaskRunning {
				t.Errorf("task=%+v, pull request=%+v; want the task held at its merge at h3 with an approval reason", got, next.PullRequest)
			}
			if !tc.owner {
				if !slices.Equal(got.Reruns, []int64{1}) || rrOwed(effects, Reviewer, 1) == 0 {
					t.Errorf("a non-owner review should rerun at place 1: reruns=%v, effects=%v", got.Reruns, effectKinds(effects))
				}
				return
			}
			if len(got.Reruns) != 0 || slices.ContainsFunc(effects, func(e Effect) bool {
				return (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) && e.Owe.Role == Reviewer
			}) {
				t.Errorf("owner acceptance was queued as worker work: reruns=%v, effects=%v", got.Reruns, effectKinds(effects))
			}
			var notices []Notice
			for _, e := range effects {
				if e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck {
					notices = append(notices, e.Notice)
				}
			}
			if len(notices) != 1 || notices[0].To != owner ||
				notices[0].Task != "a" || notices[0].Place != mergeAt || notices[0].Why == "" {
				t.Errorf("notices=%+v; want one notice to the architect for a's held merge", notices)
			}
			next.PullRequestBefore = PullRequestSnapshot{Head: next.PullRequest.Head, State: next.PullRequest.State}
			if _, repeated := Step(next, event); len(repeated) != 0 {
				t.Errorf("reobserving the same head repeated effects: %v", effectKinds(repeated))
			}
		})
	}
}
