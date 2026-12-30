package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

func TestImportKeepsCountedFailedEarlierWorkAsHistory(t *testing.T) {
	t.Parallel()
	issue, team := "LEGION-208", uuid.NewString()
	session, handoff := "failed-implementation", uuid.NewString()
	olderSession, olderHandoff := "passed-implementation", uuid.NewString()
	dir := os.Getenv("LEGION_TEST_FAILED_HISTORY_DIR")
	if dir != "" {
		var input struct {
			Issue, Session, Handoff, OlderSession, OlderHandoff string
		}
		raw, err := os.ReadFile(filepath.Join(dir, "handoffs.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
		issue, session, handoff = input.Issue, input.Session, input.Handoff
		olderSession, olderHandoff = input.OlderSession, input.OlderHandoff
	}
	const block = "b-failed-history"
	failed, binding := writeFailedHistoryRun(t, issue, block, session, handoff)
	older := reason802OlderRuns(failed)[0]
	older.Claim = ""
	older.Record.ID, older.Record.Result = uuid.NewString(), "passed"
	older.Record.Session, older.Record.Report = olderSession, olderHandoff
	stage := store.TaskWorkflowImportStage{ID: uuid.NewString(), Generation: 4, Tasks: json.RawMessage(`[
		{"id":"default","block_id":"b-failed-history","role":"implementer","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
	]`)}
	state := store.LegacyTaskState{Task: older.Task, BlockID: older.BlockID, Generation: older.Generation, State: "done", PassedHead: older.EndCommit}
	for _, tc := range []struct {
		name    string
		addRun  bool
		missing bool
		match   bool
	}{
		{name: "older-alone"},
		{name: "failed-evidence", addRun: true},
		{name: "missing-failed-handoff", addRun: true, missing: true},
		{name: "failed-with-matching-passed-head", addRun: true, match: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range []string{"forward", "reverse"} {
				t.Run(order, func(t *testing.T) {
					var source legacyTaskWorkflow
					source.Runs, source.Tasks = []store.LegacyTaskRun{older}, []store.LegacyTaskState{state}
					run := failed
					if tc.addRun {
						if tc.missing {
							run.Record.Report = ""
						}
						source.Runs = append(source.Runs, run)
					}
					if tc.match {
						source.Tasks = append(source.Tasks, store.LegacyTaskState{
							Task: run.Task, BlockID: block, Generation: run.Generation, State: "done", PassedHead: run.EndCommit,
						})
					}
					if order == "reverse" {
						slices.Reverse(source.Runs)
						slices.Reverse(source.Tasks)
					}
					imported, err := convertTaskWorkflow(issue, stage, team, source, []store.LegacyTaskBinding{binding})
					if err != nil {
						t.Fatal(err)
					}
					requireReason802HistoricalAttempt(t, imported.Attempts, older, !tc.addRun)
					if !tc.addRun || tc.missing {
						if kept := findImportAttempt(imported.Attempts, failed.Record.ID); kept != nil {
							t.Fatalf("imported a failed report without its handoff: %+v", kept)
						}
						return
					}
					kept := findImportAttempt(imported.Attempts, failed.Record.ID)
					if kept == nil {
						t.Fatalf("counted terminal failed report %s was dropped from history", failed.Record.ID)
					}
					if kept.Task != failed.Task || kept.LegacyTask != failed.Task || kept.LegacyPlace != failed.Place ||
						kept.Current || kept.Result || kept.Previous != "" || len(kept.Inputs) != 0 || kept.Decision != "fail" {
						t.Fatalf("failed report acquired workflow authority: %+v", kept)
					}
					if r := kept.Report; r == nil || r.Run != failed.Record.ID || r.Verdict != "fail" ||
						r.Session != session || r.HandoffID != handoff || r.Commit != failed.EndCommit || r.Launch != binding.Number ||
						r.PullRequest == nil || r.PullRequest.Repository != failed.PRRepo || r.PullRequest.Number != failed.PRNumber ||
						r.PullRequest.RepositoryID != 0 || r.PullRequest.PullID != 0 {
						t.Fatalf("failed report lost its original identity or acquired delivery evidence: %+v", r)
					}
					if len(kept.Launches) != 1 {
						t.Fatalf("failed report has %d launches, want its original retired launch", len(kept.Launches))
					}
					l := kept.Launches[0]
					if !l.Retired || l.Session != binding.Session || l.BindingID != binding.ID || l.Number != binding.Number ||
						l.Agent != binding.Claim || l.Placement == nil || l.Placement.PlaceKey != failed.Branch ||
						l.Placement.RepositoryID != 0 || l.Placement.PullID != 0 {
						t.Fatalf("failed report lost its original retired launch or acquired delivery evidence: %+v", l)
					}
					if dir != "" {
						body, err := json.Marshal(imported)
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(dir, tc.name+"-"+order+".json"), body, 0o600); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		})
	}
}

func writeFailedHistoryRun(t *testing.T, issue, block, session, handoff string) (store.LegacyTaskRun, store.LegacyTaskBinding) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const repository, pullNumber = "acme/widgets", 42
	current := record.Issue{Key: issue, Generation: 3, Phase: phase.Step, Repo: repository, Tree: issue}
	project := claim.ProjectOfKey(issue)
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken(projectToken, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	engine := workflow.New(records, workflow.Config{Project: project, Clock: func() time.Time { return now },
		StepAgent: func(context.Context, pgx.Tx, claim.Token) workflow.StepAgent {
			return workflow.StepAgent{Session: session}
		},
	}, quietLogger(), workflowtest.Core)
	ctx := engine.OpenFact(t.Context())
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	pull := record.PullRequest{Repo: repository, Number: pullNumber}
	version := record.PlanVersion{Issue: issue, Generation: current.Generation, Source: record.PlanSourceDefault, GivenAt: now}
	step := record.PlanStep{Issue: issue, Generation: current.Generation, Task: "default", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
	task := record.PlanTask{Issue: issue, Generation: current.Generation, Task: step.Task, BlockText: "Change the parser.",
		BlockID: block, Place: place, State: record.TaskRunning}
	var raw []byte
	binding := store.LegacyTaskBinding{ID: uuid.NewString(), Number: 7, Session: session, Claim: string(worker), Given: true, Retired: true}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $2, $1, 'Failed historical work', 'step', 3, 'in_progress', 'A', 1)`, issue, project); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		plan, err := records.Plan(ctx, tx, issue, current.Generation)
		if err != nil {
			return err
		}
		saved, _ := plan.TaskOf(task.Task)
		run, err := records.StartRun(ctx, tx, saved.ID, place, record.RunStart{Claim: worker, StartedAt: now.Add(-time.Second),
			PullRequestRead: true, PullRequest: &pull, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue, current.Generation, ref.Place(), ref.Starts()),
					Task: step.Task, Step: step.Position, Kind: "step", Role: step.Role, Type: string(step.Type),
					Agent: string(worker), Generation: current.Generation}
			},
		})
		if err != nil {
			return err
		}
		if err := engine.NameStepEnd(ctx, current, run.Ref.Place(), "failed", nil, handoff, head, nil); err != nil {
			return err
		}
		if err := engine.EndRun(ctx, tx, current, run); err != nil {
			return err
		}
		binding.Run = run.Kept.ID
		return tx.QueryRow(ctx, `select to_jsonb(r) || jsonb_build_object('record', o.payload)
			from retained_runs r join outbox o on o.issue = r.issue and o.kind = 'step_record'
				and o.payload->>'id' = r.record->>'id' and o.payload ? 'ended_at'
			where r.issue = $1 and r.record->>'id' = $2`, issue, binding.Run).Scan(&raw)
	}); err != nil {
		t.Fatalf("write and read the original failed step record: %v", err)
	}
	var failed store.LegacyTaskRun
	if err := json.Unmarshal(raw, &failed); err != nil {
		t.Fatal(err)
	}
	var ended struct {
		Record record.StepRecord
	}
	if err := json.Unmarshal(raw, &ended); err != nil {
		t.Fatal(err)
	}
	r := ended.Record
	if failed.State != "ended" || failed.Starts != 1 || failed.Role != step.Role || failed.BlockID != block ||
		failed.Task != step.Task || failed.EndCommit != head || failed.PRRepo != repository || failed.PRNumber != pullNumber ||
		r.ID != binding.Run || r.Result == nil || *r.Result != "failed" || r.Report == nil || *r.Report != handoff ||
		r.Session == nil || *r.Session != session || r.EndCommit == nil || *r.EndCommit != head || r.EndedAt == nil ||
		r.StepPullRequest == nil || r.StepPullRequest.Repo != repository || r.StepPullRequest.Number != pullNumber {
		t.Fatalf("original writer did not produce a counted terminal failure: %s", raw)
	}
	t.Logf("writer produced counted terminal failure %s, launch %d, handoff %s, session %s, revision %s, pull %s#%d",
		binding.Run, binding.Number, handoff, session, head, repository, pullNumber)
	return failed, binding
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
