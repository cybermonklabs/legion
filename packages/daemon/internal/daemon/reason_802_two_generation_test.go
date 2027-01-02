package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
					wantPlace := report.Placement{Workspace: "issue", PlaceKey: "legion/" + twoGenerationIssue,
						Repository: run.PRRepo, PullRequest: run.PRNumber, Revision: run.StartCommit}
					if len(kept.Launches) != 1 || kept.Launches[0].Placement == nil || *kept.Launches[0].Placement != wantPlace {
						t.Fatalf("selected task %s launches = %+v, want original issue placement %+v", run.Task, kept.Launches, wantPlace)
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

func TestImportKeepsTheResultOfAnEarlierPassedJoiner(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	older := reason802WriterRun{generation: 2, role: "implementer", result: "passed", head: twoGenerationPullHead,
		session: "older-implementer", handoff: uuid.NewString(), pull: 21878, passedHead: true}
	joined := reason802WriterRun{generation: 3, role: "joiner", result: "passed", head: twoGenerationPassedHead,
		session: "original-joiner", handoff: uuid.NewString(), pull: twoGenerationPull, passedHead: true}
	stage, captured, bindings := captureReason802WriterRuns(t, issue, []reason802WriterRun{older, joined})
	old, result := captured.Runs[0], captured.Runs[1]
	old.Record.Report, old.Record.Session = older.handoff, older.session
	result.Record.Report, result.Record.Session = joined.handoff, joined.session
	for _, order := range []string{"forward", "reverse"} {
		t.Run(order, func(t *testing.T) {
			source := captured
			source.Runs = slices.Clone(captured.Runs)
			source.Tasks = slices.Clone(captured.Tasks)
			if order == "reverse" {
				slices.Reverse(source.Runs)
				slices.Reverse(source.Tasks)
			}
			imported, err := convertTaskWorkflow(issue, stage, uuid.NewString(), source, bindings)
			if err != nil {
				t.Fatal(err)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, old, false)
			requireReason802HistoricalAttempt(t, imported.Attempts, result, true)
			got := findImportAttempt(imported.Attempts, result.Record.ID)
			if got.Role != "joiner" || got.Report.Launch != bindings[1].Number {
				t.Fatalf("the selected earlier result lost the joiner or their launch: %+v", got)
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
	for _, tc := range []struct {
		name     string
		role     string
		report   string
		wantKept bool
		match    bool
	}{
		{name: "older-alone"},
		{name: "failed-evidence", role: "implementer", report: handoff, wantKept: true},
		{name: "missing-failed-handoff", role: "implementer"},
		{name: "malformed-failed-handoff", role: "implementer", report: "not-a-handoff"},
		{name: "failed-with-matching-passed-head", role: "implementer", report: handoff, wantKept: true, match: true},
		{name: "failed-joiner", role: "joiner", report: handoff, wantKept: true},
		{name: "malformed-failed-joiner-handoff", role: "joiner", report: "not-a-handoff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const (
				olderHead  = "3e1556cb01234567890123456789012345678901"
				failedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			)
			older := reason802WriterRun{generation: 2, role: "implementer", result: "passed", head: olderHead,
				session: olderSession, handoff: olderHandoff, pull: 21878, passedHead: true}
			writes := []reason802WriterRun{older}
			if tc.role != "" {
				writes = append(writes, reason802WriterRun{generation: 3, role: tc.role, result: "failed", head: failedHead,
					session: session, handoff: tc.report, pull: 42, passedHead: tc.match})
			}
			stage, captured, bindings := captureReason802WriterRuns(t, issue, writes)
			olderRun := captured.Runs[0]
			olderRun.Record.Session, olderRun.Record.Report = olderSession, olderHandoff
			for _, order := range []string{"forward", "reverse"} {
				t.Run(order, func(t *testing.T) {
					source := captured
					source.Runs = slices.Clone(captured.Runs)
					source.Tasks = slices.Clone(captured.Tasks)
					if order == "reverse" {
						slices.Reverse(source.Runs)
						slices.Reverse(source.Tasks)
					}
					imported, err := convertTaskWorkflow(issue, stage, team, source, bindings)
					if err != nil {
						t.Fatal(err)
					}
					if tc.role == "" {
						requireReason802HistoricalAttempt(t, imported.Attempts, olderRun, true)
						return
					}
					failed, binding := captured.Runs[1], bindings[1]
					kept := findImportAttempt(imported.Attempts, failed.Record.ID)
					if !tc.wantKept {
						if kept != nil {
							t.Errorf("imported a failed report without a valid handoff: %+v", kept)
						}
						requireReason802HistoricalAttempt(t, imported.Attempts, olderRun, false)
						return
					}
					if kept == nil {
						t.Errorf("counted terminal failed report %s was dropped from migration history", failed.Record.ID)
					}
					requireReason802HistoricalAttempt(t, imported.Attempts, olderRun, false)
					if kept == nil {
						return
					}
					if kept.Task != failed.Task || kept.LegacyTask != failed.Task || kept.LegacyPlace != failed.Place ||
						kept.Role != tc.role || kept.Current || kept.Result || kept.Previous != "" || len(kept.Inputs) != 0 || kept.Decision != "fail" {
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

func TestImportKeepsTheFailedImplementationReturnedToItsOwnStep(t *testing.T) {
	t.Parallel()
	issue, team := "LEGION-208", uuid.NewString()
	writes := []reason802WriterRun{
		{generation: 2, role: "implementer", result: "passed", head: "3e1556cb01234567890123456789012345678901",
			session: "older-implementation", handoff: uuid.NewString(), pull: 41, passedHead: true},
		{generation: 3, role: "implementer", result: "failed", head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			session: "returned-implementation", handoff: uuid.NewString(), pull: 42, returnTo: new(1)},
	}
	stage, source, bindings := captureReason802WriterRuns(t, issue, writes)
	normalized, err := source.WithEndedReportsForImport(issue, stage.Generation)
	if err != nil {
		t.Fatal(err)
	}
	older, failed := normalized.Runs[0], normalized.Runs[1]
	if failed.Record.ReturnTo == nil || *failed.Record.ReturnTo != failed.Place {
		t.Fatalf("the original failure did not return to its own step: %+v", failed)
	}
	for _, tc := range []struct {
		name       string
		returnTo   int
		wantReport bool
	}{
		{name: "returned to the same step", returnTo: failed.Place, wantReport: true},
		{name: "returned to a different step", returnTo: failed.Place + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := source
			captured.LegacyTaskSource = normalized
			captured.Runs = slices.Clone(normalized.Runs)
			captured.Runs[1].Record.ReturnTo = new(tc.returnTo)
			imported, err := convertTaskWorkflow(issue, stage, team, captured, bindings)
			if err != nil {
				t.Fatal(err)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, older, false)
			kept := findImportAttempt(imported.Attempts, failed.Record.ID)
			if !tc.wantReport {
				if kept != nil {
					t.Fatalf("the other return acquired held implementation history: %+v", kept)
				}
				return
			}
			if kept == nil || kept.Current || kept.Result || kept.Decision != "fail" || len(kept.Inputs) != 0 ||
				kept.Report == nil || kept.Report.ReturnTo == nil || *kept.Report.ReturnTo != tc.returnTo ||
				kept.Report.HandoffID != failed.Record.Report || kept.Report.Session != failed.Record.Session ||
				kept.Report.Commit != failed.EndCommit || len(kept.Launches) != 1 ||
				!kept.Launches[0].Retired || kept.Launches[0].BindingID != bindings[1].ID {
				t.Fatalf("the returned implementation did not retain its exact retired report: %+v", kept)
			}
		})
	}
}

func writeCarriedCompletionHandoff(t *testing.T, base string, transport http.RoundTripper, issue, session, key, body string) string {
	t.Helper()
	status, reply := dispatchAnswerWithClient(t, &http.Client{Transport: transport}, base, http.MethodPost,
		"/api/v2/issues/"+issue+"/handoffs",
		map[string]string{"phase": "implement", "step_session": session, "body": body},
		func(req *http.Request) { req.Header.Set("Idempotency-Key", key) })
	if status != http.StatusCreated {
		t.Fatalf("record the handoff of %s for %s: HTTP %d %s", issue, session, status, reply)
	}
	var handoff struct {
		ID          string `json:"id"`
		StepSession string `json:"step_session"`
	}
	if err := json.Unmarshal(reply, &handoff); err != nil || handoff.ID == "" || handoff.StepSession != session {
		t.Fatalf("read the handoff of %s for %s: %s, %v", issue, session, reply, err)
	}
	return handoff.ID
}

func TestImportKeepsCarriedCompletionAndTheEarlierFailedReport(t *testing.T) {
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	transport := signedScratchDaemonTransport(t, "LEGION", http.DefaultTransport)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), transport)
	const session = "earlier-implementation"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	handoff := writeCarriedCompletionHandoff(t, board.base, transport, issue, session, "carried-completion-earlier-failure",
		`{"summary":"The implementation failed before the next change."}`)
	stage, source, bindings := captureReason802WriterRuns(t, issue, []reason802WriterRun{
		{generation: 3, role: "implementer", result: "failed", head: head,
			session: session, handoff: handoff, pull: 42, returnTo: new(1)},
	}, "default")
	converted, err := convertTaskWorkflow(issue, stage, uuid.NewString(), source, bindings)
	if err != nil {
		t.Fatal(err)
	}
	kept := findImportAttempt(converted.Attempts, bindings[0].Run)
	if !slices.Equal(converted.CompletedWithoutCommit, []string{"default"}) ||
		kept == nil || kept.Current || kept.Result || kept.Decision != "fail" || len(kept.Inputs) != 0 ||
		kept.Report == nil || kept.Report.HandoffID != handoff || kept.Report.Session != session ||
		len(kept.Launches) != 1 || !kept.Launches[0].Retired || kept.Launches[0].BindingID != bindings[0].ID {
		t.Fatalf("the writer's current completion and previous report need separate authority: %+v, attempt %+v", converted.CompletedWithoutCommit, kept)
	}
	body, err := json.Marshal(converted)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := client.ImportTaskWorkflow(ctx, issue, body)
	if err != nil || receipt.ID != stage.ID || receipt.Plan != converted.Plan.ID {
		t.Fatalf("Dispatch did not accept completion beside the retired failure under the original import: %+v, %v", receipt, err)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.ID == "default" && slot.CompletedWithoutCommit && slot.Attempt == "" && !slot.Ready
	}) || !slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.ID == kept.ID && !attempt.Current && !attempt.PassStands && !attempt.Delivered
	}) {
		t.Fatalf("the selected completion and earlier failure were not both kept: %+v", snapshot)
	}
}

func TestImportChecksCarriedCompletionAuthority(t *testing.T) {
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil)
	transport := signedScratchDaemonTransport(t, "LEGION", http.DefaultTransport)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), transport)
	failed := reason802WriterRun{generation: 3, role: "implementer", result: "failed", head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		session: "earlier-implementation-failed", pull: 42, returnTo: new(1)}
	passed := reason802WriterRun{generation: 2, role: "implementer", result: "passed", head: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		session: "earlier-implementation-passed", pull: 41, passedHead: true}
	produceStaged := func(t *testing.T, pool *store.Pool, writes ...reason802WriterRun) (string, store.TaskWorkflowImportStage, dispatch.TaskWorkflowImport) {
		t.Helper()
		var created struct {
			Key string `json:"key"`
		}
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "LEGION", "title": t.Name(), "labels": []string{"legion"}, "force": true,
		}, &created)
		issue := created.Key
		if issue == "" {
			t.Fatal("scratch Dispatch created an issue without a key")
		}
		for i := range writes {
			run := &writes[i]
			run.handoff = writeCarriedCompletionHandoff(t, board.base, transport, issue, run.session,
				"carried-completion-"+issue+"-"+run.result, `{"summary":"The implementation reported before the next change."}`)
		}
		stage, source, bindings := captureReason802WriterRunsInPool(t, pool, issue, writes, "default")
		input, err := convertTaskWorkflow(issue, stage, uuid.NewString(), source, bindings)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(input.CompletedWithoutCommit, []string{"default"}) || len(input.Attempts) != len(writes) {
			t.Fatalf("expected carried completion and %d earlier reports: %+v", len(writes), input)
		}
		for i, run := range writes {
			attempt := input.Attempts[i]
			if attempt.ID != bindings[i].Run || attempt.Task != "default" || attempt.Current || attempt.LegacyReviewID != 0 ||
				attempt.Report == nil || attempt.Report.HandoffID != run.handoff || attempt.Report.Session != run.session ||
				attempt.Report.Commit != run.head || attempt.Report.PullRequest == nil || attempt.Report.PullRequest.Number != run.pull ||
				len(attempt.Launches) != 1 || !attempt.Launches[0].Retired || attempt.Launches[0].BindingID != bindings[i].ID {
				t.Fatalf("the converter changed generation %d's earlier report: %+v", run.generation, attempt)
			}
		}
		return issue, stage, input
	}
	produce := func(t *testing.T, writes ...reason802WriterRun) (string, dispatch.TaskWorkflowImport) {
		t.Helper()
		issue, _, input := produceStaged(t, isolatedOutboxPool(t), writes...)
		return issue, input
	}
	send := func(t *testing.T, issue string, input dispatch.TaskWorkflowImport) (dispatch.TaskWorkflowImportReceipt, error) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return client.ImportTaskWorkflow(t.Context(), issue, body)
	}
	accept := func(t *testing.T, issue string, input dispatch.TaskWorkflowImport) dispatch.WorkflowSnapshot {
		t.Helper()
		receipt, err := send(t, issue, input)
		if err != nil || receipt.ID != input.ID || receipt.Plan != input.Plan.ID {
			t.Fatalf("Dispatch did not accept the import: %+v, %v", receipt, err)
		}
		snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	refuse := func(t *testing.T, issue string, input dispatch.TaskWorkflowImport) {
		t.Helper()
		receipt, err := send(t, issue, input)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
			t.Fatalf("expected 409 RUN_REPORT_CONFLICT for the import with carried completion, got receipt %+v, error %v", receipt, err)
		}
		input.CompletedWithoutCommit = nil
		accept(t, issue, input)
	}
	completed := func(snapshot dispatch.WorkflowSnapshot, task string) bool {
		return slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.ID == task && slot.CompletedWithoutCommit && slot.Attempt == "" && !slot.Ready
		})
	}

	for _, tc := range []struct {
		name   string
		change func(*dispatch.TaskImportAttempt)
	}{
		{"current-attempt", func(a *dispatch.TaskImportAttempt) { a.Current = true }},
		{"unretired-launch", func(a *dispatch.TaskImportAttempt) { a.Launches[0].Retired = false }},
		{"legacy-review", func(a *dispatch.TaskImportAttempt) {
			a.LegacyReviewID, a.Role, a.Decision = 37, "reviewer", ""
			a.Report.Status, a.Report.Verdict, a.Report.HandoffVersion = report.Historical, "pass", 1
			a.Report.ReturnTo = nil
		}},
		{"no-report", func(a *dispatch.TaskImportAttempt) { a.Report, a.Decision = nil, "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue, input := produce(t, failed)
			if input.Attempts[0].Result || input.Attempts[0].Decision != "fail" {
				t.Fatalf("expected an unselected failed report before the change: %+v", input.Attempts[0])
			}
			tc.change(&input.Attempts[0])
			refuse(t, issue, input)
		})
	}
	t.Run("omitted-prebound-launch", func(t *testing.T) {
		issue, input := produce(t, failed)
		attempt := &input.Attempts[0]
		launch := attempt.Launches[0]
		stepPath := "/api/v2/issues/" + issue + "/steps/" + attempt.ID
		status, stepBody := dispatchAnswerWithClient(t, &http.Client{Transport: transport}, board.base, http.MethodPut, stepPath, map[string]any{
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession("LEGION")},
			"task":  "default", "step": 1, "kind": "step", "type": "implementation", "role": "implementer",
			"agent": launch.Agent, "generation": failed.generation, "started_at": attempt.StartedAt,
		}, func(*http.Request) {})
		var step struct {
			ID string `json:"id"`
		}
		if status != http.StatusOK || json.Unmarshal(stepBody, &step) != nil || step.ID != attempt.ID {
			t.Fatalf("register the original positional step at %s: HTTP %d %s", stepPath, status, stepBody)
		}
		t.Logf("registered the original positional step through %s", stepPath)
		if err := client.BindReportLaunch(t.Context(), issue, attempt.ID, launch.Number, report.Binding{
			Session: launch.Session, Start: 1, BindingID: launch.BindingID,
		}); err != nil {
			t.Fatalf("bind the original launch on the positional route: %v", err)
		}
		attempt.Launches = nil
		receipt, err := send(t, issue, input)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
			t.Fatalf("the omitted active launch must refuse the carried completion: receipt %+v, error %v", receipt, err)
		}
		conn, err := pgx.Connect(t.Context(), board.database)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		checkBinding := func(wantRetired bool) {
			t.Helper()
			var binding string
			var retired bool
			err := conn.QueryRow(t.Context(), `select binding_id::text, retired from workflow_run_launches
				where issue_key = $1 and run_id = $2::uuid and launch = $3`, issue, attempt.ID, int64(launch.Number)).Scan(&binding, &retired)
			if err != nil || binding != launch.BindingID || retired != wantRetired {
				t.Fatalf("stored legacy binding %q retired=%t, want %q retired=%t, read error %v", binding, retired, launch.BindingID, wantRetired, err)
			}
		}
		checkBinding(false)
		var reportSaved, importSaved, planSaved, slotSaved, attemptSaved bool
		if err := conn.QueryRow(t.Context(), `select
			exists (select 1 from workflow_run_reports where issue_key = $1 and run_id = $2::uuid and id = $3::uuid),
			exists (select 1 from workflow_task_imports where issue_key = $1),
			exists (select 1 from workflow_nodes where kind = 'plan' and id = $4),
			exists (select 1 from workflow_task_slots where issue_key = $1),
			exists (select 1 from workflow_task_attempts where issue_key = $1 and id = $2::uuid)`,
			issue, attempt.ID, attempt.Report.ID, input.Plan.ID).
			Scan(&reportSaved, &importSaved, &planSaved, &slotSaved, &attemptSaved); err != nil {
			t.Fatalf("read the attempted import after refusal: %v", err)
		}
		if reportSaved || importSaved || planSaved || slotSaved || attemptSaved {
			t.Fatalf("the refused import left persisted state: report=%t import=%t plan=%t slot=%t attempt=%t",
				reportSaved, importSaved, planSaved, slotSaved, attemptSaved)
		}
		attempt.Launches = []dispatch.TaskImportLaunch{launch}
		snapshot := accept(t, issue, input)
		if !completed(snapshot, "default") || !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == attempt.ID && !a.Current && !a.PassStands && !a.Delivered &&
				a.Report != nil && a.Report.ID == attempt.Report.ID && len(a.Launches) == 1 &&
				a.Launches[0].Number == launch.Number && a.Launches[0].Session == launch.Session && a.Launches[0].Retired
		}) {
			t.Fatalf("the same import must keep the historical report with its exact retired binding: %+v", snapshot)
		}
		checkBinding(true)
		if replay, err := send(t, issue, input); err != nil || replay.ID != input.ID || replay.Plan != input.Plan.ID {
			t.Fatalf("the exact retirement replay lost the original import receipt: %+v, %v", replay, err)
		}
	})
	t.Run("nil-history", func(t *testing.T) {
		issue, input := produce(t, failed)
		input.Attempts = input.Attempts[:0]
		if snapshot := accept(t, issue, input); !completed(snapshot, "default") || len(snapshot.Attempts) != 0 {
			t.Fatalf("expected carried completion without a worker attempt: %+v", snapshot)
		}
	})
	t.Run("distinct-place", func(t *testing.T) {
		issue, input := produce(t, failed)
		other := input.Plan.Tasks[0]
		other.ID, other.BlockID = "docs", "b-docs"
		input.Plan.Tasks = append(input.Plan.Tasks, other)
		input.CompletedWithoutCommit = []string{"docs"}
		attempt := input.Attempts[0]
		snapshot := accept(t, issue, input)
		if !completed(snapshot, "docs") || completed(snapshot, "default") || !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == attempt.ID && a.Task == "default" && a.Report != nil && a.Report.ID == attempt.Report.ID
		}) {
			t.Fatalf("expected carried completion and the earlier report on separate tasks: %+v", snapshot)
		}
	})
	t.Run("selected-earlier-pass", func(t *testing.T) {
		issue, input := produce(t, passed)
		attempt := input.Attempts[0]
		if !attempt.Result || attempt.Decision != "pass" || attempt.Report.Verdict != "pass" {
			t.Fatalf("expected the unique earlier pass to be selected by the converter: %+v", attempt)
		}
		other := input.Plan.Tasks[0]
		other.ID, other.BlockID = "docs", "b-docs"
		input.Plan.Tasks = append(input.Plan.Tasks, other)
		input.CompletedWithoutCommit = append(input.CompletedWithoutCommit, "docs")
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := client.ImportTaskWorkflow(t.Context(), issue, body)
		if err != nil || receipt.ID != input.ID || receipt.Plan != input.Plan.ID {
			t.Fatalf("the original import with carried completion and an earlier pass: receipt %+v, error %v", receipt, err)
		}
		replay, err := client.ImportTaskWorkflow(t.Context(), issue, body)
		if err != nil || replay.ID != receipt.ID || replay.Plan != receipt.Plan || !maps.Equal(replay.StoppedReleases, receipt.StoppedReleases) {
			t.Fatalf("the original saved import replay: receipt %+v, error %v, want %+v", replay, err, receipt)
		}
		snapshot, err := client.WorkflowSnapshot(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		if !completed(snapshot, "docs") || completed(snapshot, "default") || !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == attempt.ID && !a.Current && a.PassStands && !a.Delivered && a.Report != nil &&
				a.Report.ID == attempt.Report.ID && a.Report.HandoffID == attempt.Report.HandoffID && a.Report.Commit == passed.head &&
				len(a.Launches) == 1 && a.Launches[0].Retired && a.Launches[0].Session == passed.session
		}) {
			t.Fatalf("the earlier pass should stand, with only the independent completion carried: %+v", snapshot)
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*report.ResultPullRequest, *report.Placement)
	}{
		{"malformed-repository", func(p *report.ResultPullRequest, _ *report.Placement) { p.Repository = "not-a-repository" }},
		{"different-repository", func(p *report.ResultPullRequest, _ *report.Placement) { p.Repository = "acme/other" }},
		{"different-number", func(p *report.ResultPullRequest, _ *report.Placement) { p.Number = 43 }},
		{"missing-launch-repository", func(p *report.ResultPullRequest, l *report.Placement) {
			p.Repository, l.Repository = "acme/other", ""
		}},
		{"missing-launch-number", func(p *report.ResultPullRequest, l *report.Placement) {
			p.Number, l.PullRequest = 43, 0
		}},
		{"padded-repository", func(p *report.ResultPullRequest, _ *report.Placement) { p.Repository = " acme/widgets " }},
		{"git-suffixed-repository", func(p *report.ResultPullRequest, _ *report.Placement) { p.Repository = "acme/widgets.git" }},
		{"non-ascii-launch-repository", func(_ *report.ResultPullRequest, l *report.Placement) { l.Repository = "acme/widget\u017f" }},
		{"different-repository-id", func(p *report.ResultPullRequest, l *report.Placement) {
			p.RepositoryID, l.RepositoryID = 82, 81
		}},
		{"different-pull-id", func(p *report.ResultPullRequest, l *report.Placement) {
			p.PullID, l.PullID = 410002, 410001
		}},
	} {
		t.Run("selected-earlier-pull-"+tc.name, func(t *testing.T) {
			issue, input := produce(t, passed)
			attempt := input.Attempts[0]
			pull, placement := attempt.Report.PullRequest, attempt.Launches[0].Placement
			originalPull, originalPlacement := *pull, *placement
			tc.change(pull, placement)
			receipt, err := send(t, issue, input)
			var refusal *dispatch.Error
			if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
				t.Fatalf("expected 409 RUN_REPORT_CONFLICT for report pull %s#%d and launch pull %s#%d, got receipt %+v, error %v",
					pull.Repository, pull.Number, placement.Repository, placement.PullRequest, receipt, err)
			}
			*pull, *placement = originalPull, originalPlacement
			accept(t, issue, input)
		})
	}
	t.Run("unselected-earlier-pull-conflicts-with-launch", func(t *testing.T) {
		issue, input := produce(t, failed)
		input.CompletedWithoutCommit = nil
		attempt := input.Attempts[0]
		attempt.Report.PullRequest.Number = 43
		receipt, err := send(t, issue, input)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
			t.Fatalf("expected 409 RUN_REPORT_CONFLICT for an earlier report on another pull, got receipt %+v, error %v", receipt, err)
		}
		attempt.Report.PullRequest.Number = 42
		snapshot := accept(t, issue, input)
		if !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == attempt.ID && !a.Current && !a.PassStands && a.Report != nil &&
				a.Report.ID == attempt.Report.ID && a.Report.PullRequest != nil && a.Report.PullRequest.Number == 42
		}) {
			t.Fatalf("corrected import lost the original earlier report: %+v", snapshot.Attempts)
		}
	})
	t.Run("selected-earlier-pass-requires-the-issues-daemon", func(t *testing.T) {
		issue, input := produce(t, passed)
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OTHER", "name": "Other scratch project"}, nil)
		other := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "OTHER", http.DefaultTransport))
		receipt, err := other.ImportTaskWorkflow(t.Context(), issue, body)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "RUN_REPORT_FORBIDDEN" {
			t.Fatalf("expected 403 RUN_REPORT_FORBIDDEN for another daemon, got receipt %+v and error %v", receipt, err)
		}
		snapshot := accept(t, issue, input)
		if !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == input.Attempts[0].ID && a.PassStands }) {
			t.Fatalf("the issue's daemon did not import the selected earlier pass: %+v", snapshot.Attempts)
		}
	})
	for _, tc := range []struct {
		name             string
		changeLaunch     bool
		standingPull     *report.ResultPullRequest
		suppliedPull     *report.ResultPullRequest
		standingVerdict  *string
		standingDecision string
		failedTasks      []string
		stepResult       string
		stepRole         string
		standingReturn   *int
		failedHistory    bool
		asCurrent        bool
		ordinaryRole     *string
		conflict         bool
	}{
		{name: "different-launch", changeLaunch: true, conflict: true},
		{name: "different-pull", standingPull: &report.ResultPullRequest{Repository: "acme/widgets", Number: 43}, conflict: true},
		{name: "different-stable-pull",
			standingPull: &report.ResultPullRequest{Repository: "acme/widgets", Number: 41, RepositoryID: 81, PullID: 410001},
			suppliedPull: &report.ResultPullRequest{Repository: "acme/widgets", Number: 41, RepositoryID: 81, PullID: 410002}, conflict: true},
		{name: "non-ascii-repository", standingPull: &report.ResultPullRequest{Repository: "acme/widget\u017f", Number: 41}, conflict: true},
		{name: "conflicting-verdict", standingVerdict: new("fail"), conflict: true},
		{name: "conflicting-return", failedHistory: true, standingReturn: new(2), conflict: true},
		{name: "conflicting-verdict-with-role-override", standingVerdict: new("fail"), ordinaryRole: new("reviewer"), conflict: true},
		{name: "conflicting-return-with-omitted-role", failedHistory: true, standingReturn: new(2), ordinaryRole: new(""), conflict: true},
		{name: "conflicting-verdict-reclassified-as-current", standingVerdict: new("fail"), asCurrent: true, conflict: true},
		{name: "conflicting-return-reclassified-as-current", failedHistory: true, standingReturn: new(2), asCurrent: true, conflict: true},
		{name: "conflicting-pull-reclassified-as-current", standingPull: &report.ResultPullRequest{Repository: "acme/widgets", Number: 43}, asCurrent: true, conflict: true},
		{name: "selected-pass-disagrees-with-stored-decision", standingDecision: "fail", conflict: true},
		{name: "selected-pass-disagrees-with-named-failure", standingVerdict: new(""), failedTasks: []string{"default"}, conflict: true},
		{name: "selected-pass-disagrees-with-ended-step", standingVerdict: new(""), stepResult: "failed", conflict: true},
		{name: "selected-pass-disagrees-with-standing-return", standingVerdict: new(""), standingReturn: new(1), conflict: true},
		{name: "selected-pass-reclassifies-an-ended-review", standingVerdict: new(""), stepResult: "passed", stepRole: "reviewer", conflict: true},
		{name: "matching-pull", standingPull: &report.ResultPullRequest{Repository: "ACME/Widgets", Number: 41}},
		{name: "use-the-launch-pull"},
		{name: "legacy-implementer-omitted-verdict", standingVerdict: new("")},
		{name: "legacy-implementer-confirmed-by-ended-step", standingVerdict: new(""), stepResult: "passed"},
		{name: "matching-ordinary-with-omitted-role", ordinaryRole: new("")},
	} {
		t.Run("selected-earlier-standing-report-"+tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			run := passed
			if tc.failedHistory {
				run = failed
			}
			issue, stage, input := produceStaged(t, pool, run)
			if tc.ordinaryRole != nil {
				input.CompletedWithoutCommit = nil
				input.Attempts[0].Role = *tc.ordinaryRole
			}
			attempt := &input.Attempts[0]
			if tc.asCurrent {
				input.CompletedWithoutCommit = nil
				attempt.Current, attempt.Result = true, false
			}
			launch := attempt.Launches[0]
			if tc.stepResult != "" {
				role := run.role
				if tc.stepRole != "" {
					role = tc.stepRole
				}
				err := client.PutStep(t.Context(), issue, attempt.ID, report.StepWrite{
					StepRun: report.StepRun{
						StepIdentity: report.StepIdentity{
							Task: &attempt.LegacyTask, Step: &attempt.LegacyPlace, Kind: new("step"),
							Role: &role, Agent: &launch.Agent, Generation: new(int64(run.generation)),
						},
						Session: &launch.Session, StartedAt: attempt.StartedAt, EndedAt: new(time.Now().UTC()),
						Result: &tc.stepResult, Report: &attempt.Report.HandoffID,
						Repo: &launch.Placement.Repository, PullRequest: &launch.Placement.PullRequest,
					},
					EndCommit: &attempt.Report.Commit,
				})
				if err != nil {
					t.Fatalf("write the signed terminal positional step: %v", err)
				}
			}
			standingID := uuid.NewString()
			conn, err := pgx.Connect(t.Context(), board.database)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			standingVerdict := attempt.Report.Verdict
			if tc.standingVerdict != nil {
				standingVerdict = *tc.standingVerdict
			}
			if _, err := conn.Exec(t.Context(), `with prior_launch as (
				insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement, retired)
				values ($1, $2::uuid, $3, 'default', 'step', 1, 1, $4, $5::uuid, $6, true)
				returning issue_key, run_id, launch
			)
			insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id, result_pull_request, return_to, task_decision)
			select $7::uuid, issue_key, run_id, launch, 'Original accepted report', $11, $8, coalesce($14::text[], '{}'),
				$9::uuid, $10, $12, nullif($13, '')
			from prior_launch`,
				issue, attempt.ID, int64(launch.Number), launch.Session, launch.BindingID, launch.Placement,
				standingID, attempt.Report.Commit, attempt.Report.HandoffID, tc.standingPull, standingVerdict, tc.standingReturn,
				tc.standingDecision, tc.failedTasks); err != nil {
				t.Fatalf("keep the original standing report and launch: %v", err)
			}
			attempt.Report.Summary = ""
			if tc.suppliedPull != nil {
				attempt.Report.PullRequest = tc.suppliedPull
			}
			if tc.changeLaunch {
				next := launch
				next.Number++
				next.BindingID = uuid.NewString()
				attempt.Launches = append(attempt.Launches, next)
				attempt.Report.Launch = uint64(next.Number)
			}
			if tc.conflict {
				body, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				sealed, err := store.KeepTaskWorkflowImport(t.Context(), pool, issue, stage, body)
				if err != nil {
					t.Fatal(err)
				}
				runtime := workflowRuntime{pool: pool, dispatch: client}
				var refusal *dispatch.Error
				err = runtime.prepareTaskWorkflow(t.Context(), issue)
				if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
					t.Fatalf("expected the staged import to receive 409 RUN_REPORT_CONFLICT, got %v", err)
				}
				retained, err := store.ReadTaskWorkflowImport(t.Context(), pool, issue)
				if err != nil || retained.ID != stage.ID || retained.Imported || string(retained.Payload) != string(sealed) ||
					string(retained.Legacy) != string(stage.Legacy) {
					t.Fatalf("the daemon changed the stage after the refusal: import %s, completed %v, error %v", retained.ID, retained.Imported, err)
				}
				var state, verdict, decision string
				var returnTo *int
				if err := conn.QueryRow(t.Context(), `select state, verdict, coalesce(task_decision, ''), return_to
					from workflow_run_reports where id = $1::uuid`, standingID).Scan(&state, &verdict, &decision, &returnTo); err != nil ||
					state != "accepted" || verdict != standingVerdict || decision != tc.standingDecision ||
					(returnTo == nil) != (tc.standingReturn == nil) || returnTo != nil && *returnTo != *tc.standingReturn {
					t.Fatalf("the refused import changed the standing report: state %q, verdict %q, decision %q, return %v, error %v",
						state, verdict, decision, returnTo, err)
				}
				var attempts, slots, imports, launches, reports int
				if err := conn.QueryRow(t.Context(), `select
					(select count(*) from workflow_task_attempts where issue_key = $1),
					(select count(*) from workflow_task_slots where issue_key = $1),
					(select count(*) from workflow_task_imports where issue_key = $1),
					(select count(*) from workflow_run_launches where issue_key = $1),
					(select count(*) from workflow_run_reports where issue_key = $1)`, issue).
					Scan(&attempts, &slots, &imports, &launches, &reports); err != nil ||
					attempts != 0 || slots != 0 || imports != 0 || launches != 1 || reports != 1 {
					t.Fatalf("the refused import left changes: %d attempts, %d slots, %d imports, %d launches, %d reports, error %v",
						attempts, slots, imports, launches, reports, err)
				}
				return
			}
			snapshot := accept(t, issue, input)
			if !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.ID == attempt.ID && a.PassStands && a.Report != nil && a.Report.ID == standingID &&
					a.Report.Launch == uint64(launch.Number) && a.Report.Status == report.Applied && a.Report.Verdict == standingVerdict
			}) {
				t.Fatalf("the selected earlier result lost its standing report and launch: %+v", snapshot.Attempts)
			}
			if replay, err := send(t, issue, input); err != nil || replay.ID != input.ID || replay.Plan != input.Plan.ID {
				t.Fatalf("standing-report replay lost the original import receipt: %+v, %v", replay, err)
			}
		})
	}
	t.Run("unselected-earlier-pass", func(t *testing.T) {
		issue, input := produce(t, passed, failed)
		earlier, later := input.Attempts[0], input.Attempts[1]
		if earlier.Result || earlier.Decision != "pass" || earlier.Report.Verdict != "pass" || later.Result || later.Decision != "fail" {
			t.Fatalf("expected the newer counted failure to leave the earlier pass as history: %+v", input.Attempts)
		}
		snapshot := accept(t, issue, input)
		if !completed(snapshot, "default") || len(snapshot.Attempts) != 2 {
			t.Fatalf("expected carried completion with both earlier reports: %+v", snapshot)
		}
		for _, old := range input.Attempts {
			if !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.ID == old.ID && !a.Current && !a.PassStands && !a.Delivered && a.Decision == old.Decision &&
					a.Report != nil && a.Report.ID == old.Report.ID && a.Report.HandoffID == old.Report.HandoffID &&
					a.Report.Commit == old.Report.Commit && a.Report.Verdict == old.Report.Verdict
			}) {
				t.Fatalf("earlier report %s was lost or gained result authority: %+v", old.Report.ID, snapshot.Attempts)
			}
		}
	})
}

type reason802WriterRun struct {
	generation         uint64
	role, result, head string
	session, handoff   string
	pull               int
	returnTo           *int
	passedHead         bool
}

func captureReason802WriterRuns(t *testing.T, issue string, writes []reason802WriterRun, completed ...string) (store.TaskWorkflowImportStage, legacyTaskWorkflow, []store.LegacyTaskBinding) {
	t.Helper()
	return captureReason802WriterRunsInPool(t, isolatedOutboxPool(t), issue, writes, completed...)
}

func captureReason802WriterRunsInPool(t *testing.T, pool *store.Pool, issue string, writes []reason802WriterRun, completed ...string) (store.TaskWorkflowImportStage, legacyTaskWorkflow, []store.LegacyTaskBinding) {
	t.Helper()
	const (
		block      = "b-failed-history"
		repository = "acme/widgets"
	)
	records := record.NewStore()
	st := openOutboxStore(t, pool)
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
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	ctx := t.Context()
	putPlan := func(ctx context.Context, tx pgx.Tx, generation uint64, role string) (record.PlanTask, error) {
		version := record.PlanVersion{Issue: issue, Generation: generation, Source: record.PlanSourceDefault, GivenAt: now}
		task := record.PlanTask{Issue: issue, Generation: generation, Task: "default", BlockText: "Change the parser.",
			BlockID: block, Place: place, State: record.TaskRunning}
		step := record.PlanStep{Issue: issue, Generation: generation, Task: task.Task, Position: place.Position,
			Role: role, Type: "implementation", Agent: "implementer"}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return record.PlanTask{}, err
		}
		plan, err := records.Plan(ctx, tx, issue, generation)
		if err != nil {
			return record.PlanTask{}, err
		}
		saved, _ := plan.TaskOf(task.Task)
		return saved, nil
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq, repo)
			values ($1, $2, $1, 'Failed historical work', 'step', 4, 'in_progress', 'A', 1, $3)`, issue, project, repository); err != nil {
			return err
		}
		current, err := putPlan(ctx, tx, 4, "implementer")
		if err != nil {
			return err
		}
		if slices.Contains(completed, current.Task) {
			if err := records.MoveTask(ctx, tx, current.ID, place, record.TaskDone); err != nil {
				return err
			}
			return records.MarkEndedUnmerged(ctx, tx, issue, current.Generation, completed)
		}
		return records.MoveTask(ctx, tx, current.ID, record.TaskPlace{}, record.TaskWaiting)
	}); err != nil {
		t.Fatal(err)
	}
	var bindings []store.LegacyTaskBinding
	for _, want := range writes {
		current := record.Issue{Key: issue, Generation: want.generation, Phase: phase.Step, Repo: repository, Tree: issue}
		engine := workflow.New(records, workflow.Config{Project: project, Clock: func() time.Time { return now },
			StepAgent: func(context.Context, pgx.Tx, claim.Token) workflow.StepAgent {
				return workflow.StepAgent{Session: want.session}
			},
		}, quietLogger(), workflowtest.Core)
		binding := store.LegacyTaskBinding{ID: uuid.NewString(), Number: 7, Session: want.session, Claim: string(worker), Given: true, Retired: true}
		if err := store.Transact(engine.OpenFact(ctx), pool, func(ctx context.Context, tx pgx.Tx) error {
			saved, err := putPlan(ctx, tx, want.generation, want.role)
			if err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, saved.ID, place, record.RunStart{Claim: worker, StartedAt: now.Add(-time.Second),
				PullRequestRead: true, PullRequest: &record.PullRequest{Repo: repository, Number: want.pull},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(issue, want.generation, ref.Place(), ref.Starts()),
						Task: saved.Task, Step: place.Position, Kind: "step", Role: want.role, Type: "implementation",
						Agent: string(worker), Generation: want.generation}
				}})
			if err != nil {
				return err
			}
			binding.Run = run.Kept.ID
			if err := engine.NameStepEnd(ctx, current, run.Ref.Place(), want.result, want.returnTo, want.handoff, want.head, nil); err != nil {
				return err
			}
			if err := engine.EndRun(ctx, tx, current, run); err != nil {
				return err
			}
			if !want.passedHead {
				return nil
			}
			if err := records.SetPassedHead(ctx, tx, issue, want.generation, saved.Task, want.head); err != nil {
				return err
			}
			return records.MoveTask(ctx, tx, saved.ID, place, record.TaskDone)
		}); err != nil {
			t.Fatalf("write the original generation %d step: %v", want.generation, err)
		}
		bindings = append(bindings, binding)
	}
	wayBack, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, wayBack); err != nil {
		t.Fatalf("restore the positional schema without changing the legacy records: %v", err)
	}
	var runs, outbox string
	if err := pool.QueryRow(ctx, `select
		(select jsonb_agg(to_jsonb(r) order by r.generation, r.task, r.kind, r.place, r.starts)::text from step_starts r where r.issue = $1),
		(select jsonb_agg(to_jsonb(o) order by o.id)::text from outbox o where o.issue = $1 and o.kind = 'step_record')`, issue).Scan(&runs, &outbox); err != nil {
		t.Fatalf("read the original positional runs and outbox rows: %v", err)
	}
	for i, want := range writes {
		var raw json.RawMessage
		if err := pool.QueryRow(ctx, `select payload from outbox where issue = $1 and kind = 'step_record'
			and payload->>'id' = $2 and payload ? 'ended_at'`, issue, bindings[i].Run).Scan(&raw); err != nil {
			t.Fatalf("read the writer's terminal outbox row for generation %d: %v", want.generation, err)
		}
		var ended record.StepRecord
		if err := json.Unmarshal(raw, &ended); err != nil {
			t.Fatal(err)
		}
		gotHandoff := ""
		if ended.Report != nil {
			gotHandoff = *ended.Report
		}
		if ended.ID != bindings[i].Run || ended.Role != want.role || ended.Result == nil || *ended.Result != want.result ||
			gotHandoff != want.handoff || ended.Session == nil || *ended.Session != want.session || ended.EndCommit == nil ||
			*ended.EndCommit != want.head || ended.EndedAt == nil || ended.StepPullRequest == nil ||
			ended.StepPullRequest.Repo != repository || ended.StepPullRequest.Number != want.pull {
			t.Fatalf("original writer did not enqueue generation %d's exact terminal step: %s", want.generation, raw)
		}
	}
	if n, err := st.Migrate(ctx); err != nil || n != 1 {
		t.Fatalf("reapply the actual task cutover and recapture the legacy writer: %d migrations, %v", n, err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	var original struct {
		Runs   json.RawMessage `json:"runs"`
		Outbox json.RawMessage `json:"outbox"`
	}
	if err := json.Unmarshal(stage.Legacy, &original); err != nil {
		t.Fatal(err)
	}
	if string(original.Runs) != runs || string(original.Outbox) != outbox {
		t.Fatal("migration did not preserve the full original runs and step_record rows separately")
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		t.Fatal(err)
	}
	if stage.Generation != 4 || len(source.Runs) != len(writes) {
		t.Fatalf("migration captured generation %d and %d runs, want generation 4 and %d runs", stage.Generation, len(source.Runs), len(writes))
	}
	for i, run := range source.Runs {
		want := writes[i]
		if run.Generation != int64(want.generation) || run.State != "ended" || run.Starts <= 0 || run.Role != want.role ||
			run.BlockID != block || run.Task != "default" || run.EndCommit != want.head || run.PRRepo != repository ||
			run.PRNumber != want.pull || run.Record.ID != bindings[i].Run || run.Record.Result != "" ||
			run.Record.Report != "" || run.Record.EndedAt != nil {
			t.Fatalf("migration did not capture generation %d's original ended positional row: %+v", want.generation, run)
		}
		t.Logf("migration captured counted %s %s at generation %d, session %s, handoff %q, revision %s, pull %s#%d",
			want.role, want.result, want.generation, want.session, want.handoff, want.head, repository, want.pull)
	}
	return stage, source, bindings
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
