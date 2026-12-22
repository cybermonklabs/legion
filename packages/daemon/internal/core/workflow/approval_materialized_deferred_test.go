package workflow

import (
	"slices"
	"testing"
)

func TestALegacyCarryQueuesAReviewerOnlyAtMergeEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
	}{
		{name: "the pull request stays open", state: PullRequestOpen},
		{name: "the pull request merges before entry", state: PullRequestMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := State{Issue: issueKey, Generation: 3, Owner: owner,
				Tasks: []Task{{ID: "a", At: 2, State: TaskRunning, PullState: PullRequestOpen, PullRepo: "o/r", PullNumber: 7,
					Line: []LineStep{
						{Phase: Reviewing, Type: TypeReview, Role: Reviewer, Claim: cReviewer},
						{Phase: Retro, Role: Implementer, Claim: cImplementer},
						{Phase: Merging, Role: Merger, Claim: cMerger},
					}}},
				Runs:        []Run{run(2, Implementer, cImplementer, 2)},
				PullRequest: abYes("h2"),
			}
			beforeMerge, effects := Step(start, abChange(abGitHub("h3"), "synchronize", false))
			if task := beforeMerge.Tasks[0]; task.At != 2 || len(task.Reruns) != 0 || rrOwed(effects, Reviewer, 1) != 0 {
				t.Errorf("forward merge while at retro: place=%d reruns=%v effects=%v; want no reviewer rerun before merge entry", task.At, task.Reruns, effectKinds(effects))
			}
			if pr := beforeMerge.PullRequest; pr.Head != "h3" || pr.Approval.Yes || pr.ResetWhy == "" {
				t.Fatalf("forward merge left pull request %+v; want h3 with missing approval and a reason", pr)
			}
			beforeMerge.Tasks[0].PullState = tc.state
			beforeMerge.PullRequest.State = tc.state
			retro := retroReport(4, "reviewed the plan")
			retro.Commit = "h3"
			merge, effects := Step(beforeMerge, NewReport(400, retro))
			if task := merge.Tasks[0]; task.At != 3 || task.State != TaskRunning || !slices.Equal(task.Reruns, []int64{1}) {
				t.Errorf("merge entry left task %+v; want a running merge with just the reviewer rerun", task)
			}
			var entries []int64
			for _, effect := range effects {
				if effect.Kind == EffectOweTask && effect.Owe.Role == Reviewer && effect.Owe.Place == 1 {
					entries = append(entries, effect.Owe.Entry)
				}
			}
			if len(entries) != 1 || slices.Contains(effectKinds(effects), EffectTakeMerge) {
				t.Fatalf("merge entry owed reviewer entries %v and emitted %v; want one review start and no take of the merge yet", entries, effectKinds(effects))
			}
			if _, again := Step(merge, abChange(merge.PullRequest, "synchronize", false)); rrOwed(again, Reviewer, 1) != 0 {
				t.Errorf("a second observation owed the review again: %v", effectKinds(again))
			}
			review := reviewedAt("h3")
			review.Entry = entries[0]
			// The adapter records the pull request selected when it delivers the reviewer start.
			merge.Runs = slices.Clone(merge.Runs)
			for i := range merge.Runs {
				if r := &merge.Runs[i]; r.Task == "a" && r.Place == 1 && r.Role == Reviewer && r.Entry == review.Entry {
					r.PullRequest = 7
				}
			}
			finished, effects := Step(merge, NewReport(500, review))
			if task := finished.Tasks[0]; len(task.Reruns) != 0 || !rrEndsAt(effects, 1) {
				t.Errorf("the reviewer did not complete its rerun: task=%+v effects=%v", task, effectKinds(effects))
			}
			if took := slices.Contains(effectKinds(effects), EffectTakeMerge); took != (tc.state == PullRequestMerged) {
				t.Errorf("after the rerun took merge=%t, pull request state=%s", took, tc.state)
			}
		})
	}
}
