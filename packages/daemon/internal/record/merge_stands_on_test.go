package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Every read of a task's pull request at its merge reads the pull request the merge stands on
// (INFRA-3570 S3; finding 1 of the reviews of PR #11469 at be92baa2): the one the workflow core bound
// the merge to (plan_tasks.merge_pull) while that one stands open or merged as the issue's own
// (mergeStandsOn, IssueMerged), whatever ranks first and whatever a run of the merge names, since no
// run of a bound merge decides (boundMergeRun). Task a stands at its merge; its merger's run named
// #41, onto a base of its own, and ended; #42 then opened onto the issue's base, which the ranking
// names first. The reads are those the loader, the engine and the daemon take a task's pull request
// from: PullRequestRowOfTask (the task's own, the workflow core's Task.PullNumber),
// PullRequestRowOfLatestRun and LatestRunPullRequest (the run first), MergeRunPullRequestRow (the
// merge's, run first) and TaskPullRequestRows (each task's own first).
//
// The control is a merge bound to none, as before the upgrade: the ended run names #41 and the
// ranking #42, as on main. Bound to #41 while it stands open, or once it merged as the issue's own,
// or bound to #42, every read names the bound one. Bound to #41 once it closed unmerged, or once it
// merged into another issue's branch as a root's merge does (MergedIntoIssueBase with no
// MergedAsOwn: no merge of the root's own, whose work a later pull request carries, as followsMerge
// reads it; a child's such merge is recorded merged as its own and keeps its place, pickOwnRow), the
// replacement #42, which ranks first, is the
// task's own (the core then binds the merge to it, resetForReplacement), never #41, which the ended
// run names. Bound to #42 once it merged, the merge read is #42's (the quality review at 0bb019a7).
func TestEveryReadOfATaskAtItsMergeReadsThePullRequestItsMergeIsBoundTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		bound            int
		state41, state42 PullRequestState
		// stacked41 records #41's merge as one into another issue's branch (MergedIntoIssueBase).
		stacked41 bool
		// own is the task's own pull request and the merge's (PullRequestRowOfTask,
		// TaskPullRequestRows, MergePullRequestRow); runOwned is the merge read run first
		// (MergeRunPullRequestRow); ran says the merge's ended run decides.
		own, runOwned int
		ran           bool
	}{
		{name: "control: bound to none", state41: PullRequestOpen, state42: PullRequestOpen, own: 42, runOwned: 41, ran: true},
		{name: "bound to #41, open on its own base", bound: 41, state41: PullRequestOpen, state42: PullRequestOpen, own: 41, runOwned: 41},
		{name: "bound to #41, merged as the issue's own", bound: 41, state41: PullRequestMerged, state42: PullRequestOpen, own: 41, runOwned: 41},
		{name: "bound to #42", bound: 42, state41: PullRequestOpen, state42: PullRequestOpen, own: 42, runOwned: 42},
		{name: "bound to #41, closed unmerged", bound: 41, state41: PullRequestClosed, state42: PullRequestOpen, own: 42, runOwned: 42},
		{name: "bound to #41, merged into another issue's branch", bound: 41, state41: PullRequestMerged, stacked41: true,
			state42: PullRequestOpen, own: 42, runOwned: 42},
		{name: "bound to #42, merged", bound: 42, state41: PullRequestOpen, state42: PullRequestMerged, own: 42, runOwned: 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			start := runStart(place.StepPlace("a"), claim.Token("legion-legion-legion-208-merger"), planGivenAt)
			start.Entry = RunEntry{Entry: 1}
			run, err := records.StartRun(ctx, tx, task, place, start)
			must(t, err)
			if ended := end(t, tx, run.Ref); ended.PullRequest == nil || !ended.PullRequest.Names(issue.Repo, 41) {
				t.Fatalf("the merger's ended run names %+v, want #41, the premise", ended.PullRequest)
			}
			second := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Number: 42, Base: issue.DefaultBranch,
				HeadSHA: "head-42", State: tc.state42, Failing: []string{}}
			if tc.state42 == PullRequestMerged {
				second.MergeSHA, second.MergedAt = "merge-42", planGivenAt
			}
			must(t, records.PutPullRequest(ctx, tx, second))
			if tc.state41 != PullRequestOpen {
				first.State, first.MergedIntoIssueBase = tc.state41, tc.stacked41
				if tc.state41 == PullRequestMerged {
					first.MergeSHA, first.MergedAt = "merge-41", planGivenAt
				}
				must(t, records.PutPullRequest(ctx, tx, first))
			}
			if tc.bound != 0 {
				must(t, records.SetMergePull(ctx, tx, issue.Key, issue.Generation, "a", tc.bound))
			}

			own, err := records.PullRequestRowOfTask(ctx, tx, task)
			must(t, err)
			merge, err := records.MergePullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			rows, err := records.TaskPullRequestRows(ctx, tx, issue.Key)
			must(t, err)
			if own == nil || own.Number != tc.own || merge == nil || merge.Number != tc.own || len(rows) == 0 || rows[0].Number != tc.own {
				t.Fatalf("task a's own pull request reads %+v, the merge's %+v, its rows %+v first; want #%d for each", own, merge, rows, tc.own)
			}
			runRow, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, task, place)
			must(t, err)
			named, namedRan, err := records.LatestRunPullRequest(ctx, tx, task, place)
			must(t, err)
			if ran != tc.ran || namedRan != tc.ran || tc.ran && (runRow == nil || runRow.Number != 41 || !named.Names(issue.Repo, 41)) {
				t.Fatalf("the merge's latest run reads %+v (decides %t) and names %+v (decides %t); want it to decide %t, naming #41",
					runRow, ran, named, namedRan, tc.ran)
			}
			if runOwned, err := records.MergeRunPullRequestRow(ctx, tx, issue.Key); err != nil || runOwned == nil || runOwned.Number != tc.runOwned {
				t.Fatalf("the merge read run first is %+v (%v), want #%d", runOwned, err, tc.runOwned)
			}
		})
	}
}
