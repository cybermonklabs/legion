package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
				requireReason802HistoricalAttempt(t, imported.Attempts, run, false)
			}
			for _, run := range source.Runs {
				switch run.Record.ID {
				case twoGenerationWorkRun:
					if tc.missingEvidence {
						if kept := findImportAttempt(imported.Attempts, run.Record.ID); kept != nil {
							t.Fatalf("work without a handoff supplied an imported report: %+v", kept)
						}
						continue
					}
					requireReason802HistoricalAttempt(t, imported.Attempts, run, tc.want == run.Record.ID)
				case twoGenerationSecondRun:
					requireReason802HistoricalAttempt(t, imported.Attempts, run, false)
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

	t.Run("independent-task-generations-and-unrelated-block", func(t *testing.T) {
		stage, source := twoGenerationSource(t, twoGenerationPassedHead)
		stage.Tasks = json.RawMessage(`[
			{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true},
			{"id":"docs","block_id":"b-docs","role":"implementer","generation":4,"legacy_task":"docs","legacy_place":2,"merges":true}
		]`)
		source.Runs[0].BlockID, source.Runs[1].BlockID = "b-default", "b-default"
		source.Tasks[0].BlockID, source.Tasks[1].BlockID = "b-default", "b-default"
		newest := source.Runs[0]
		olderDefault := reason802OlderRuns(newest)
		olderDocs := olderDefault[0]
		olderDocs.Task, olderDocs.BlockID, olderDocs.Place = "docs", "b-docs", 2
		olderDocs.PRNumber = 21879
		olderDocs.Record.ID = "10fa355a-cc9e-42b6-938a-6b9ac27be296"
		olderDocs.Record.Report = "2232f055-24f7-44f8-b44f-8d0b79625d58"
		olderDocs.Record.Session = "session-9633-generation-2-docs"
		unrelated := newest
		unrelated.Task, unrelated.BlockID, unrelated.Place = "docs", "b-retired-docs", 2
		unrelated.Record.ID, unrelated.Record.Report, unrelated.Record.Session = twoGenerationSecondRun, twoGenerationSecondReport, twoGenerationSecondSession
		source.Runs = append(source.Runs, olderDefault...)
		source.Runs = append(source.Runs, olderDocs, unrelated)
		source.Tasks = append(source.Tasks,
			store.LegacyTaskState{Task: "default", BlockID: "b-default", Generation: 2, State: "done", PassedHead: olderDefault[0].EndCommit},
			store.LegacyTaskState{Task: "docs", BlockID: "b-docs", Generation: 2, State: "done", PassedHead: olderDocs.EndCommit},
			store.LegacyTaskState{Task: "docs", BlockID: "b-retired-docs", Generation: 3, State: "done", PassedHead: unrelated.EndCommit},
		)
		for _, order := range []string{"forward", "reverse"} {
			t.Run(order, func(t *testing.T) {
				ordered := source
				if order == "reverse" {
					ordered.Runs, ordered.Tasks = slices.Clone(source.Runs), slices.Clone(source.Tasks)
					slices.Reverse(ordered.Runs)
					slices.Reverse(ordered.Tasks)
				}
				imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, ordered, nil)
				if err != nil {
					t.Fatal(err)
				}
				if imported.Plan == nil || len(imported.Plan.Tasks) != 2 {
					t.Fatalf("imported plan = %+v, want the two selected tasks", imported.Plan)
				}
				for taskID, blockID := range map[string]string{"default": "b-default", "docs": "b-docs"} {
					if !slices.ContainsFunc(imported.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool {
						return task.ID == taskID && task.BlockID == blockID
					}) {
						t.Fatalf("imported plan tasks = %+v, want %s to retain block %s", imported.Plan.Tasks, taskID, blockID)
					}
				}
				if kept := findImportAttempt(imported.Attempts, unrelated.Record.ID); kept != nil {
					t.Fatalf("unrelated block supplied an imported attempt: %+v", kept)
				}
				if len(imported.Attempts) != 5 {
					t.Fatalf("imported attempts = %+v, want the four retained reports and current planner", imported.Attempts)
				}
				for _, run := range []store.LegacyTaskRun{newest, olderDocs} {
					requireReason802HistoricalAttempt(t, imported.Attempts, run, true)
					kept := findImportAttempt(imported.Attempts, run.Record.ID)
					if len(kept.Launches) != 1 || kept.Launches[0].Placement == nil || kept.Launches[0].Placement.PlaceKey != run.BlockID {
						t.Fatalf("selected task %s launches = %+v, want placement on original block %s", run.Task, kept.Launches, run.BlockID)
					}
				}
				for _, run := range olderDefault {
					requireReason802HistoricalAttempt(t, imported.Attempts, run, false)
				}
			})
		}
	})

	t.Run("crossed-block-passed-head", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			selectedHead string
			otherHead    string
			wantResult   bool
		}{
			{name: "other-block-matches", selectedHead: twoGenerationPullHead, otherHead: twoGenerationPassedHead},
			{name: "selected-block-matches", selectedHead: twoGenerationPassedHead, otherHead: twoGenerationPullHead, wantResult: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, order := range []string{"forward", "reverse"} {
					t.Run(order, func(t *testing.T) {
						stage, source := twoGenerationSource(t, twoGenerationPassedHead)
						stage.Tasks = json.RawMessage(`[
							{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
						]`)
						source.Runs[0].BlockID, source.Runs[1].BlockID = "b-default", "b-default"
						source.Tasks[0].BlockID, source.Tasks[0].PassedHead = "b-default", tc.selectedHead
						source.Tasks[1].BlockID = "b-default"
						source.Tasks = append(source.Tasks, store.LegacyTaskState{
							Task: twoGenerationTask, BlockID: "b-retired", Generation: 3, State: "done", PassedHead: tc.otherHead,
						})
						work := source.Runs[0]
						if order == "reverse" {
							slices.Reverse(source.Runs)
							slices.Reverse(source.Tasks)
						}
						imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
						if err != nil {
							t.Fatal(err)
						}
						requireReason802HistoricalAttempt(t, imported.Attempts, work, tc.wantResult)
					})
				}
			})
		}
	})

	for _, tc := range []struct {
		name         string
		currentIndex int
	}{
		{name: "current-report-first", currentIndex: 0},
		{name: "current-report-last", currentIndex: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const handoff = "9f72e8b9-2035-410e-92a1-2fde3d054a1b"
			const currentCommit = twoGenerationPullHead
			binding := store.LegacyTaskBinding{
				ID: "e8434ae6-2dd4-4c47-bed5-094224ef9568", Run: twoGenerationPlannerRun, Number: 7,
				Claim: "current-planner-claim", Session: twoGenerationPlannerSession, Given: true, Retired: true,
			}
			stage, source := twoGenerationSource(t, twoGenerationPassedHead)
			historical := source.Runs[0]
			planner := &source.Runs[1]
			planner.State, planner.Claim, planner.Wait = "closed", binding.Claim, nil
			planner.Record.Result, planner.Record.Report = "failed", handoff
			planner.EndCommit, planner.Record.EndCommit = currentCommit, currentCommit
			if tc.currentIndex == 0 {
				slices.Reverse(source.Runs)
			}
			imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, []store.LegacyTaskBinding{binding})
			if err != nil {
				t.Fatal(err)
			}
			if len(imported.Attempts) != 2 || imported.Attempts[tc.currentIndex].ID != twoGenerationPlannerRun {
				t.Fatalf("imported attempts = %+v, want current run at index %d", imported.Attempts, tc.currentIndex)
			}
			current := imported.Attempts[tc.currentIndex]
			if !current.Current || current.Result || current.Task != twoGenerationTask || current.Decision != "fail" ||
				current.Report == nil || current.Report.Verdict != "fail" || current.Report.Run != twoGenerationPlannerRun ||
				current.Report.HandoffID != handoff || current.Report.Session != binding.Session || current.Report.Launch != binding.Number ||
				current.Report.Commit != currentCommit {
				t.Fatalf("current attempt lost its exact report at %s: %+v, report %+v", currentCommit, current, current.Report)
			}
			if len(current.Launches) != 1 {
				t.Fatalf("current attempt launches = %+v, want the recorded launch only", current.Launches)
			}
			launch := current.Launches[0]
			if launch.BindingID != binding.ID || launch.Number != binding.Number || launch.Session != binding.Session ||
				launch.Agent != binding.Claim || !launch.Retired {
				t.Fatalf("current launch = %+v, want the retired binding %+v", launch, binding)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, historical, false)
		})
	}

	for _, tc := range []struct {
		name       string
		role       string
		verdict    string
		passedHead bool
		uncounted  bool
		wantResult bool
	}{
		{name: "newer-passed-head-without-work-run", passedHead: true},
		{name: "counted-newer-pass-without-passed-head", role: "implementer", verdict: "passed"},
		{name: "counted-newer-run-without-passed-head", role: "implementer", verdict: "failed"},
		{name: "planning-only-newer-activity", role: "planner", verdict: "failed", wantResult: true},
		{name: "uncounted-newer-activity", role: "implementer", verdict: "failed", uncounted: true, wantResult: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage, source := twoGenerationSource(t, twoGenerationPassedHead)
			stage.Tasks = json.RawMessage(`[
				{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
			]`)
			source.Tasks[0].BlockID, source.Tasks[1].BlockID = "b-default", "b-default"
			if !tc.passedHead {
				source.Tasks[0].PassedHead = ""
			}
			source.Runs[0].BlockID, source.Runs[1].BlockID = "b-default", "b-default"
			older := reason802OlderRuns(source.Runs[0])[0]
			newer := source.Runs[0]
			newer.Role, newer.Record.Result, newer.Record.Report = tc.role, tc.verdict, ""
			newer.EndCommit, newer.Record.EndCommit, newer.PRRepo, newer.PRNumber = "", "", "", 0
			if tc.uncounted {
				newer.Starts, newer.Record.ID = 0, ""
			}
			newerID := newer.ID(twoGenerationIssue)
			source.Tasks = append(source.Tasks, store.LegacyTaskState{
				Task: twoGenerationTask, BlockID: "b-default", Generation: 2, State: "done", PassedHead: older.EndCommit,
			})
			source.Runs = []store.LegacyTaskRun{older, source.Runs[1]}
			if tc.role != "" {
				source.Runs = append(source.Runs, newer)
			}
			assertResult := func(t *testing.T, want bool) {
				t.Helper()
				imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, source, nil)
				if err != nil {
					t.Fatal(err)
				}
				if kept := findImportAttempt(imported.Attempts, newerID); kept != nil {
					t.Fatalf("newer evidence supplied an imported delivery: %+v", kept)
				}
				requireReason802HistoricalAttempt(t, imported.Attempts, older, want)
			}
			if tc.wantResult {
				assertResult(t, true)
			} else {
				t.Run("with-sole-newer-fact", func(t *testing.T) {
					assertResult(t, false)
				})
				t.Run("clear-sole-newer-fact", func(t *testing.T) {
					if tc.passedHead {
						source.Tasks[0].PassedHead = ""
					} else {
						source.Runs[2].Record.Result = ""
					}
					assertResult(t, true)
				})
			}
		})
	}
}

func requireReason802HistoricalAttempt(t *testing.T, attempts []dispatch.TaskImportAttempt, run store.LegacyTaskRun, result bool) {
	t.Helper()
	attempt := findImportAttempt(attempts, run.Record.ID)
	if attempt == nil || attempt.Task != run.Task || attempt.LegacyTask != run.Task || attempt.LegacyPlace != run.Place ||
		attempt.Current || attempt.Result != result || attempt.Decision != "pass" {
		t.Fatalf("generation %d run %s imported as %+v, want historical task %s with result=%v", run.Generation, run.Record.ID, attempt, run.Task, result)
	}
	report := attempt.Report
	if report == nil || report.Run != run.Record.ID || report.HandoffID != run.Record.Report ||
		report.Commit != run.EndCommit || report.Session != run.Record.Session || report.PullRequest == nil ||
		report.PullRequest.Repository != run.PRRepo || report.PullRequest.Number != run.PRNumber {
		t.Fatalf("generation %d run %s lost its exact report: %+v", run.Generation, run.Record.ID, report)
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
