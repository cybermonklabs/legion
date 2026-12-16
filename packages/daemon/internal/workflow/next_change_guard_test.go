package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The guard of a next change is the engine's startChangeIfDue (next_change.go), and no rule of it is
// the workflow core's (INFRA-3570 row 6, Main's decision of 2026-12-16: ChangeGuard leaves the Lean
// copy). Three conditions hold the change, each read here on its own, through each path that still
// asks the guard while a reason waits:
//
//   - an open run of the issue, of any generation (next_change.go:701-709);
//   - an issue out of the workflow (record.InWorkflow, next_change.go:677);
//   - a tree that lingers (next_change.go:710).
//
// The paths: a read of the checks that fails, through the judge of the close (close_wait.go:1117);
// a production check's fail (check.go:750); and a role's report_defect, which judges the close in
// verifying (waitNamesDefects, judgeCloseNoting). The owning architect reports, the reporter
// mayReportDefect accepts from retro on. A report_defect in a tree that lingers is refused before
// any guard (defectReport's TREE_LINGERING), so that path has no lingering case.
//
// The open run here is a run of an older generation, which only the production check's path keeps
// open through its fact: on the other two the same fact's settle ends a run of a generation that is
// over and asks the guard again at that end (run_end.go:509, changeAfterRunEnds), so the change
// starts there whatever the guard did at the read. On those two paths the open run is the retro
// beside the merge, which stays open until its report:
// TestADefectsNextChangeWaitsForTheOpenRetroBesideTheMerge holds the change at the read and at the
// report_defect and starts it at the retro's end, the fourth way the guard is asked. The core's
// record_defect, the fifth caller (core_doors.go's RecordDefect), is gone with it.
//
// This test replaces TestADefectsNextChangeStartsBeforeAnyMergeOnceNoRunIsOpen and
// TestNoNextChangeStartsForAnIssueOutOfTheWorkflow, which drove the guard through that removed
// caller.
//
// Against origin/main two of the three conditions are new: the read of the open runs, and the
// out-of-workflow gate, where origin tests the phase alone (issue.Phase != phase.Verifying), so a
// parked issue in verifying starts its change there. The lingering tree's return is origin's. The
// baseline, with no condition holding, starts the change on every path, so a guard that held
// everything fails it.
func TestTheNextChangesGuardReadsEachConditionOnEveryPath(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name     string
		lingers  bool
		olderRun bool
		ask      func(t *testing.T, rig *waitRig)
	}{
		{name: "a read of the checks that fails", lingers: true, ask: func(t *testing.T, rig *waitRig) {
			rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
		}},
		{name: "a production check's fail", lingers: true, olderRun: true, ask: func(t *testing.T, rig *waitRig) {
			rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
		}},
		{name: "the owning architect's report_defect", ask: func(t *testing.T, rig *waitRig) {
			if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleArchitect,
				By: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), Text: "The retry never stops past its budget.",
				Head: headOne}); result.Refusal != nil {
				t.Fatalf("the architect's report_defect was refused: %+v", result.Refusal)
			}
		}},
	} {
		for _, tc := range []struct {
			name     string
			seed     func(t *testing.T, rig *waitRig)
			holds    bool
			lingers  bool
			olderRun bool
		}{
			{name: "no condition holds", seed: func(*testing.T, *waitRig) {}},
			{name: "a run of an older generation is open", seed: seedGoneTasksRun, holds: true, olderRun: true},
			{name: "the issue is out of the workflow", seed: parkWaitRoot, holds: true},
			{name: "the tree lingers", seed: lingerTree, holds: true, lingers: true},
		} {
			if tc.lingers && !path.lingers || tc.olderRun && !path.olderRun {
				continue
			}
			t.Run(path.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, claim.RoleTester)
				mergedRoot(t, rig)
				rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
				if got := rig.issue(waitRoot); got.MergerCompletionOwed || got.NextChange != 0 {
					t.Fatalf("%s before the path owes its merger's completion %t, next change %d; want neither",
						waitRoot, got.MergerCompletionOwed, got.NextChange)
				}
				tc.seed(t, rig)

				path.ask(t, rig)
				if got := rig.issue(waitRoot); (got.NextChange == 0) != tc.holds {
					t.Fatalf("%s with %s: %s stands at generation %d with next change %d; want the change %s",
						path.name, tc.name, waitRoot, got.Generation, got.NextChange, heldOrStarted(tc.holds))
				}
			})
		}
	}
}

// heldOrStarted names what the guard did, for a failure's words.
func heldOrStarted(held bool) string {
	if held {
		return "held"
	}
	return "started"
}

// parkWaitRoot parks the rig's root in backlog, a status a person or the controller takes an issue
// out of the workflow with (record.OutOfWorkflow), while it still stands in verifying.
func parkWaitRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	root := rig.issue(waitRoot)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	seedIssue(t, rig.pool, root)
}

// A run still open an hour after the merge holds the next change: changeDue's hour, which starts
// the change when the merger's completion never comes, no longer starts it while a run of the
// issue is open (the parent's ruling of 2026-12-16 on INFRA-3570 row 6: no exception for any run).
// The merge itself ends the merger's run, its completion still owed (MergerCompletionOwed), so
// the run that stays open is the retro beside the merge: LEGION-208 runs to merging and merges,
// and its merger never completes and its retro never reports. The read of a failed check an hour
// and a minute after the merge starts no change. Its control: the retro's report then ends the
// last open run, and the change starts at that end (changeAfterRunEnds), the merger's completion
// still owed. Before the guard, the read past the hour started the change with the retro's run
// open (c28 of TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro, as it stood).
func TestARunStillOpenAnHourAfterTheMergeHoldsTheNextChange(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	if !issueRecord(t, r.pool, key).MergerCompletionOwed {
		t.Fatalf("%s after the merge owes no merger's completion, want it owed", key)
	}
	open := openRunsNow(t, r.pool, key)
	if len(open) != 1 || open[0].Role != claim.RoleImplementer {
		t.Fatalf("the open runs of %s after the merge = %+v, want the retro beside the merge alone: the merge ends the merger's run", key, open)
	}

	r.at(time.Hour + time.Minute)
	r.readChecks("read-the-fail:"+key, key, 1, failing("c-after", "merge-42"))
	if root := issueRecord(t, r.pool, key); root.Generation != 1 || root.NextChange != 0 {
		t.Fatalf("%s after the read past the hour stands at generation %d with next change %d; want the change held at generation 1 while the retro's run is open",
			key, root.Generation, root.NextChange)
	}

	r.at(time.Hour + 2*time.Minute)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro beside the merge's report was refused: %+v", result.Refusal)
	}
	if root := issueRecord(t, r.pool, key); root.Generation != 2 || root.NextChange != 2 {
		t.Fatalf("%s after the retro's report stands at generation %d with next change %d; want the change started, generation 2",
			key, root.Generation, root.NextChange)
	}
}
