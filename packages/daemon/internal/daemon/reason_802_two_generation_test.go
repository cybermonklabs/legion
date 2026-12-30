package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestImportSelectsTheUniqueResultOfTheNewestEarlierGeneration(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("LEGION_REASON802_DIR")
	if artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); artifacts != "" && os.Getenv("LEGION_TEST_REASON802_GENERATIONS_WRITE") == "1" {
		dir = filepath.Join(artifacts, "reason802-generations")
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, want      string
		oneOlder        bool
		reversed        bool
		missingEvidence bool
		currentReport   bool
		superseded      bool
		ambiguous       bool
	}{
		{name: "newest-delivered", want: twoGenerationWorkRun},
		{name: "reversed-order", reversed: true, want: twoGenerationWorkRun},
		{name: "missing-newest-evidence", oneOlder: true, missingEvidence: true},
		{name: "current-report", oneOlder: true, currentReport: true},
		{name: "superseded-newest-head", oneOlder: true, superseded: true},
		{name: "ambiguous-newest-generation", oneOlder: true, ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage, source := twoGenerationSourceWith(t, twoGenerationPassedHead, tc.ambiguous)
			older := reason802OlderRuns(source.Runs[0])
			source.Tasks = append(source.Tasks, store.LegacyTaskState{
				Task: twoGenerationTask, Generation: 2, State: "done", PassedHead: older[0].EndCommit,
			})
			if tc.oneOlder {
				older = older[:1]
			}
			if tc.missingEvidence {
				source.Runs[0].Record.Report = ""
			}
			if tc.superseded {
				source.Tasks[0].PassedHead = twoGenerationPullHead
			}
			if tc.currentReport {
				planner := &source.Runs[1]
				planner.State = "closed"
				planner.Record.Result = "passed"
				planner.Record.Report = "9f72e8b9-2035-410e-92a1-2fde3d054a1b"
			}
			source.Runs = slices.Concat(older, source.Runs)
			if tc.reversed {
				slices.Reverse(source.Runs)
				slices.Reverse(source.Tasks)
			}
			imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			if dir != "" && os.Getenv("LEGION_TEST_REASON802_GENERATIONS_WRITE") == "1" {
				body, err := json.MarshalIndent(imported, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, tc.name+".json"), append(body, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var selected []string
			for _, attempt := range imported.Attempts {
				if attempt.Result {
					selected = append(selected, attempt.ID)
				}
			}
			for _, run := range older {
				kept := findImportAttempt(imported.Attempts, run.Record.ID)
				if kept == nil || kept.Current || kept.Report == nil || kept.Report.Commit != run.EndCommit ||
					kept.Report.HandoffID != run.Record.Report || kept.Report.PullRequest == nil || kept.Report.PullRequest.Number != 21878 {
					t.Fatalf("older generation did not retain the original delivery history for %s: %+v", run.Record.ID, kept)
				}
			}
			planner := findImportAttempt(imported.Attempts, twoGenerationPlannerRun)
			if planner == nil || !planner.Current || (planner.Report != nil) != tc.currentReport {
				t.Fatalf("generation 4 lost its exact planner state: %+v", planner)
			}
			if tc.want != "" {
				kept := findImportAttempt(imported.Attempts, tc.want)
				if kept == nil || kept.Current || kept.Report == nil || kept.Report.Commit != twoGenerationPassedHead ||
					kept.Report.HandoffID != twoGenerationReport || kept.Report.Session != twoGenerationWorkSession ||
					kept.Report.PullRequest == nil || kept.Report.PullRequest.Repository != twoGenerationRepository ||
					kept.Report.PullRequest.Number != twoGenerationPull {
					t.Fatalf("generation 3 lost the exact delivery of pull %d: %+v", twoGenerationPull, kept)
				}
				if !slices.Equal(selected, []string{tc.want}) {
					t.Errorf("selected result %v, want exactly generation 3 attempt %s", selected, tc.want)
				}
			} else if len(selected) != 0 {
				t.Errorf("selected result %v, want no earlier result", selected)
			}
		})
	}
}

func reason802OlderRuns(prior store.LegacyTaskRun) []store.LegacyTaskRun {
	const head = "3e1556cb01234567890123456789012345678901"
	first := prior
	first.Generation, first.EndCommit, first.PRNumber = 2, head, 21878
	first.Record.ID = "1440cf74-0000-4000-8000-000000000001"
	first.Record.Report = "fe18dffd-0000-4000-8000-000000000001"
	first.Record.EndCommit = head
	first.Record.Session = "session-9633-generation-2-first"
	second := first
	second.Starts++
	second.Record.ID = "15114d8e-0000-4000-8000-000000000002"
	second.Record.Report = "67d4e96c-0000-4000-8000-000000000002"
	second.Record.Session = "session-9633-generation-2-second"
	return []store.LegacyTaskRun{first, second}
}
