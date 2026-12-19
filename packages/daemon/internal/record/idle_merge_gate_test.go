package record_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A merged pull request that ranks first on the merging task's branch does not finish its merge
// while the applicable run still names an open pull request. The merger's run names #41, onto a
// non-default base, then ends; #42 merges onto the default base and wins the branch ranking.
// FillIdleClaimsAt must leave the merger owed its turn, as workflow.PhaseFinished does, and read
// the merge as finished only once #41 itself merges. Before the task has any run, the same branch
// rows keep the pre-run lookup and #42 finishes merging.
func TestTheIdleMergeGateReadsThePullRequestItsEndedMergerRunNames(t *testing.T) {
	t.Parallel()
	for _, ran := range []bool{false, true} {
		name := "before the first run"
		if ran {
			name = "the ended run names the open pull request"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
			issue := issueFixture(planIssue)
			issue.Phase = phase.Merging
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
			place := TaskPlace{Kind: PlaceMerge}
			tasks := []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
				BlockText: "Build the widget.", Merges: true, State: TaskRunning, Place: place}}
			seedPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
				tasks, implementerSteps(issue.Key, issue.Generation, "a"))
			task, branch := tasks[0].ID, tasks[0].Branch
			first := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Number: 41,
				Base: "feature/widget", HeadSHA: "head-41", State: PullRequestOpen, Failing: []string{}}
			must(t, records.PutPullRequest(ctx, tx, first))
			const token claim.Token = "legion-legion-legion-208-merger"
			if ran {
				start := runStart(place.StepPlace("a"), token, planGivenAt)
				start.Entry = RunEntry{Entry: 1}
				run, err := records.StartRun(ctx, tx, task, place, start)
				must(t, err)
				end(t, tx, run.Ref)
			}
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch,
				Number: 42, Base: issue.DefaultBranch, HeadSHA: "head-42", MergeSHA: "merge-42",
				State: PullRequestMerged, MergedAt: planGivenAt, Failing: []string{}}))
			ranked, err := records.MergePullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			if ranked == nil || ranked.Number != 42 || !MergedInMerging(ranked, phase.Merging) {
				t.Fatalf("the ranked merge row = %+v, want merged #42 onto the default base, the premise", ranked)
			}
			own, err := records.MergeRunPullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			want := 42
			if ran {
				want = 41
			}
			if own == nil || own.Number != want {
				t.Fatalf("the run-owned merge row = %+v, want #%d (has an ended run: %t)", own, want, ran)
			}
			claims := []pods.IdleClaim{{Token: token, Role: claim.RoleMerger}}
			must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
			if claims[0].MergedInMerging != !ran {
				t.Fatalf("the merger's idle view has MergedInMerging %t, want %t (has an ended run: %t)",
					claims[0].MergedInMerging, !ran, ran)
			}
			if ran && claims[0].RowEntry != 1 {
				t.Fatalf("the merger's idle view reads entry %d, want entry 1 of the ended run", claims[0].RowEntry)
			}
			first.State, first.MergeSHA, first.MergedAt = PullRequestMerged, "merge-41", planGivenAt
			must(t, records.PutPullRequest(ctx, tx, first))
			must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
			if !claims[0].MergedInMerging {
				t.Fatal("the merger is still owed merging after its own pull request merged")
			}
		})
	}
}
