package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func heldOrStarted(held bool) string {
	if held {
		return "held"
	}
	return "started"
}

func parkWaitRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	root := rig.issue(waitRoot)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	seedIssue(t, rig.pool, root)
}

func TestARunStillOpenAfterTheMergeHoldsTheNextChange(t *testing.T) {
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

	mustTake(t, "the merger's completion", r.apply("merger-complete:"+key, intake.HandoffComplete{Issue: key,
		Role: claim.RoleMerger, Claim: claim.Token(treeRoleToken(t, key, claim.RoleMerger)), Generation: 1,
		Summary: "merged", Commit: headOne}))
	r.at(time.Minute)
	r.readChecks("read-the-fail:"+key, key, 1, failing("c-after", "merge-42"))
	if root := issueRecord(t, r.pool, key); root.Generation != 1 || root.NextChange != 0 {
		t.Fatalf("%s after the read stands at generation %d with next change %d; want the change held at generation 1 while the retro's run is open",
			key, root.Generation, root.NextChange)
	}

	r.at(2 * time.Minute)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro beside the merge's report was refused: %+v", result.Refusal)
	}
	if root := issueRecord(t, r.pool, key); root.Generation != 2 || root.NextChange != 2 {
		t.Fatalf("%s after the retro's report stands at generation %d with next change %d; want the change started, generation 2",
			key, root.Generation, root.NextChange)
	}
}
