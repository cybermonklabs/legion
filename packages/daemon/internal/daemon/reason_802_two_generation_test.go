package daemon

import (
	"testing"
)

// TestTheTwoGenerationImportKeepsTheDeliveredEarlierReport states what R20 requires of the upgrade:
// the import preserves valid evidence. INFRA-9633's valid evidence is generation 3's accepted
// implementation report at 8f0ecfb8 and the pull request that merged it. Generation 4 exists only
// because of the daemon's unmerged_head reason and has nothing to deliver.
//
// The control is generation 4's own slot: the import must still carry the planner's task, so a
// failure here names lost evidence and not an empty import.
func TestTheTwoGenerationImportKeepsTheDeliveredEarlierReport(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
	if err != nil {
		t.Fatalf("convert the two-generation workflow of %s: %v", twoGenerationIssue, err)
	}

	if imported.Plan == nil || len(imported.Plan.Tasks) != 1 || imported.Plan.Tasks[0].ID != twoGenerationTask {
		t.Fatalf("the imported plan is %+v, want generation 4's one %s task: the control is not reached",
			imported.Plan, twoGenerationTask)
	}

	var delivered, planner int
	for _, attempt := range imported.Attempts {
		if attempt.ID == twoGenerationPlannerRun {
			planner++
			continue
		}
		if attempt.Report == nil {
			continue
		}
		if attempt.Report.Commit == twoGenerationPassedHead && attempt.Report.PullRequest != nil &&
			attempt.Report.PullRequest.Number == twoGenerationPull {
			delivered++
		}
	}
	if planner != 1 {
		t.Fatalf("the import carries %d attempts of generation 4's planner, want exactly 1: attempts %+v",
			planner, imported.Attempts)
	}
	if delivered != 1 {
		t.Fatalf("the import carries %d attempts reporting generation 3's delivered commit %s on %s#%d, want exactly 1. "+
			"Attempts: %+v. The upgrade preserves valid evidence (R20); without that report Dispatch can prove no delivery "+
			"for this issue and no verified close is possible.",
			delivered, twoGenerationPassedHead, twoGenerationRepository, twoGenerationPull, imported.Attempts)
	}
}

// TestTheTwoGenerationImportCarriesNoGenerationFourWork is the guard on the fixture itself: the
// import must invent no work for generation 4. Its planner has no report, no commit and no pull.
func TestTheTwoGenerationImportCarriesNoGenerationFourWork(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
	if err != nil {
		t.Fatalf("convert the two-generation workflow of %s: %v", twoGenerationIssue, err)
	}
	for _, attempt := range imported.Attempts {
		if attempt.ID != twoGenerationPlannerRun {
			continue
		}
		if attempt.Report != nil {
			t.Fatalf("generation 4's planner was imported with report %+v, want none: it built nothing", attempt.Report)
		}
	}
	if len(imported.CompletedWithoutCommit) != 0 {
		t.Fatalf("the import names %v as completed without a commit, want none: generation 3 passed at a commit",
			imported.CompletedWithoutCommit)
	}
}
