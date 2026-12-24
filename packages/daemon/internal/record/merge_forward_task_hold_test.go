package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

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
			must(t, writeIssue(ctx, tx, records, issue))
			place := TaskPlace{Kind: PlaceMerge}
			putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
				[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
					BlockText: "Build the widget.", Merges: true, State: TaskRunning, Place: place}}, nil)
			task := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
			branch, err := records.AssignTaskBranch(ctx, tx, task)
			must(t, err)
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
			must(t, FillIdleClaimsAt(ctx, records, tx, issue.Key, issue.Generation, phase.Merging, claims))
			if claims[0].MergedInMerging != !ran {
				t.Fatalf("the merger's idle view has MergedInMerging %t, want %t (has an ended run: %t)",
					claims[0].MergedInMerging, !ran, ran)
			}
			if ran && claims[0].RowEntry != 1 {
				t.Fatalf("the merger's idle view reads entry %d, want entry 1 of the ended run", claims[0].RowEntry)
			}
			first.State, first.MergeSHA, first.MergedAt = PullRequestMerged, "merge-41", planGivenAt
			must(t, records.PutPullRequest(ctx, tx, first))
			must(t, FillIdleClaimsAt(ctx, records, tx, issue.Key, issue.Generation, phase.Merging, claims))
			if !claims[0].MergedInMerging {
				t.Fatal("the merger is still owed merging after its own pull request merged")
			}
		})
	}
}

func TestATreeClearKeepsBothTaskMergersRunSelectedRows(t *testing.T) {
	t.Parallel()
	ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
	root := issueFixture(planIssue)
	root.Parent = nil
	must(t, writeIssue(ctx, tx, records, root))
	child := issueFixture("LEGION-209")
	child.Tree, child.Parent, child.Phase = root.Key, &root.Key, phase.Merging
	must(t, writeIssue(ctx, tx, records, child))
	place := TaskPlace{Kind: PlaceMerge}
	putPlan(t, tx, PlanVersion{Issue: child.Key, Generation: child.Generation, Version: 1,
		ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
		[]PlanTask{
			{Issue: child.Key, Generation: child.Generation, Task: "a", PlanVersion: 1, BlockText: "Ship a.", Merges: true, State: TaskRunning, Place: place},
			{Issue: child.Key, Generation: child.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship b.", Merges: true, State: TaskRunning, Place: place},
		}, nil)
	for i, name := range []string{"a", "b"} {
		task := taskOf(t, tx, child.Key, child.Generation, name).ID
		branch, err := records.AssignTaskBranch(ctx, tx, task)
		must(t, err)
		pr := PullRequest{Issue: child.Key, Repo: child.Repo, Branch: branch, Number: 41 + i,
			Base: "feature/widget", HeadSHA: "head-" + name, State: PullRequestOpen, Failing: []string{}}
		must(t, records.PutPullRequest(ctx, tx, pr))
		start := runStart(place.StepPlace(name), "legion-legion-legion-209-merger", planGivenAt)
		start.Entry = RunEntry{Entry: int64(i + 1)}
		run, err := records.StartRun(ctx, tx, task, place, start)
		must(t, err)
		end(t, tx, run.Ref)
		pr.State, pr.MergeSHA, pr.MergedAt = PullRequestMerged, "merge-"+name, planGivenAt
		must(t, records.PutPullRequest(ctx, tx, pr))
		if name == "b" {
			pr.Number, pr.Base = 43, child.DefaultBranch
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
	}
	_, err := records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation, forgetNothing)
	must(t, err)
	for _, number := range []int{41, 42, 43} {
		pr, err := records.PullRequestRowByNumber(ctx, tx, child.Repo, number)
		must(t, err)
		if want := number != 43; (pr != nil) != want {
			t.Errorf("after its tree clears, child pull request #%d exists: %t, want %t", number, pr != nil, want)
		}
	}
}
