package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before left task a of an issue at its review, step 2, in a launching session it never
// served. It counted no start there, so the store holds no step_starts row at the place, or only an
// uncounted one. The boot of the release that counted starts opened that run (workflow's
// OpenUncountedRuns) at the next count. The import keeps that run identity as the attempt's, binds the
// reviewer's recorded session as its live launch, gives that session the task's process custody, and
// writes the run's step_starts row with the import. A run a counted row stands for keeps its own identity,
// and the import opens no second run beside it.
func TestTaskWorkflowImportKeepsTheRunTheReleaseBeforeLeftUncounted(t *testing.T) {
	t.Parallel()
	const (
		issue    = "TRC4E46E-1"
		importID = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		counted  = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		reviewer = "legion-trc4e46e-trc4e46e-1-reviewer"
		session  = "ses_reviewer_trc4e46e-1"
	)
	place := record.StepPlace{Task: "a", Kind: "step", Place: 2}
	for _, tc := range []struct {
		name    string
		earlier string
		served  int
		want    string
		opened  bool
	}{
		{name: "no row at the place", want: workflow.StepID(issue, 1, place, 0), opened: true},
		{name: "an uncounted row at the place",
			earlier: fmt.Sprintf(`{"task":"a","kind":"step","place":2,"starts":3,"generation":1,"entry":1,"run":"uncounted","claim":%q,"role":"reviewer"}`, reviewer),
			want:    workflow.StepID(issue, 1, place, 4), opened: true},
		{name: "a counted run at the place",
			earlier: fmt.Sprintf(`{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer","record":{"id":%q}}`, reviewer, counted),
			served:  1, want: counted},
		{name: "a run an earlier boot opened at the count 0",
			earlier: fmt.Sprintf(`{"task":"a","kind":"step","place":2,"starts":0,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer","record":{"id":%q}}`, reviewer, counted),
			served:  1, want: counted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
				{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[
					{"role":"implementer","claim":"legion-trc4e46e-trc4e46e-1-implementer","entry":0,"step_task":"a","step_place":1,
					 "completed_at":"2026-12-27T22:00:00Z"},
					{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":%d}],
				"runs":[%s]
			}`, reviewer, reviewer, session, tc.served, tc.earlier))}

			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			attempt := findImportAttempt(imported.Attempts, tc.want)
			if attempt == nil || !attempt.Current || attempt.Task != "converted-review" || attempt.Role != "reviewer" {
				t.Fatalf("the import's attempts are %+v, want the current reviewer attempt %s of task converted-review", imported.Attempts, tc.want)
			}
			if len(attempt.Launches) != 1 || attempt.Launches[0].Retired || attempt.Launches[0].Session != session ||
				attempt.Launches[0].Number != 1 || attempt.Launches[0].Agent != reviewer {
				t.Fatalf("attempt %s has the launches %+v, want one live launch: %s's recorded session %s at generation 1", tc.want, attempt.Launches, reviewer, session)
			}
			current := 0
			for _, other := range imported.Attempts {
				if other.Task == "converted-review" && other.Current {
					current++
				}
			}
			if current != 1 {
				t.Fatalf("task converted-review has %d current attempts in %+v, want one", current, imported.Attempts)
			}
			processes := source.processes(issue, imported)
			if len(processes) != 1 || processes[0].Attempt != tc.want || processes[0].Claim != reviewer || processes[0].Session != session ||
				processes[0].Generation != 1 || processes[0].Launch != 1 {
				t.Fatalf("the import gives the process custody %+v, want %s's session %s at generation 1 on attempt %s", processes, reviewer, session, tc.want)
			}
			opened := source.openedUncountedRuns(issue, imported)
			if !tc.opened {
				if len(opened) != 0 {
					t.Fatalf("the import opens the runs %+v beside the run a counted row stands for", opened)
				}
				return
			}
			if len(opened) != 1 || opened[0].ID(issue) != tc.want || opened[0].Entry != 1 || opened[0].Claim != reviewer ||
				opened[0].Role != "reviewer" || opened[0].State != "open" || opened[0].Record.Type != "review" ||
				opened[0].StartedAt == nil || opened[0].StartedAt.Format("15:04") != "23:00" {
				t.Fatalf("the import opens the runs %+v, want one open run %s: entry 1, claim %s, started at the reviewer's entry", opened, tc.want, reviewer)
			}
		})
	}
}

// A step the release before left running whose phase row names no claim still working it has no run
// the import can open. The import names the step and why, and gives it no attempt.
func TestTaskWorkflowImportNamesTheStepWhoseUncountedRunItCannotOpen(t *testing.T) {
	t.Parallel()
	const issue = "TRC4E46E-2"
	stage := store.TaskWorkflowImportStage{ID: "8d0f6a51-2f7e-4c41-9a8e-0b6f1f5c2d17", Generation: 1, Tasks: json.RawMessage(`[
		{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
		{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a"]}
	]`), Legacy: json.RawMessage(`{
		"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
		"phases":[{"role":"implementer","claim":"legion-trc4e46e-trc4e46e-2-implementer","entry":0,"step_task":"a","step_place":1,
			"completed_at":"2026-12-27T22:00:00Z"}],
		"claims":[],
		"runs":[]
	}`)}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		t.Fatal(err)
	}
	gaps, err := source.UncountedRunGaps(issue, stage.Generation, stage.Tasks)
	if err != nil {
		t.Fatal(err)
	}
	if want := []store.UncountedRunGap{{Task: "a", Place: 2, Reason: store.UncountedRunNoClaim}}; !slices.Equal(gaps, want) {
		t.Fatalf("the import names the gaps %+v, want %+v", gaps, want)
	}
	imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
	if err != nil {
		t.Fatalf("convert the import: %v", err)
	}
	if opened := source.openedUncountedRuns(issue, imported); len(opened) != 0 {
		t.Fatalf("the import opens the runs %+v, want none", opened)
	}
	for _, attempt := range imported.Attempts {
		if attempt.Task == "converted-review" {
			t.Fatalf("the import gives the review step the attempt %+v, want none", attempt)
		}
	}
}

// The release before left the review of task a launching with no counted start, after the
// implementation ended at the head of the issue's open pull request. The import opens the review's
// run at that head on that pull request, as a counted start records it, so the review attests the
// implementation and its launch works at that head. Where the branch holds no open pull request, or
// two, the run names no head and the review attests nothing.
func TestTaskWorkflowImportOpensAnUncountedReviewAtTheOpenPullRequestsHead(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC4E46E-3"
		importID    = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		implemented = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		handoff     = "7917c689-caa4-4f2b-bf86-3d6ace8dc7cf"
		implementer = "legion-trc4e46e-trc4e46e-3-implementer"
		reviewer    = "legion-trc4e46e-trc4e46e-3-reviewer"
		session     = "ses_reviewer_trc4e46e-3"
		head        = "e322e40000000000000000000000000000000000"
	)
	review := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: "step", Place: 2}, 0)
	pull := fmt.Sprintf(`{"repo":"acme/widgets","number":7,"branch":%q,"state":"open","head_sha":%q}`, claim.IssueBranch(issue), head)
	for _, tc := range []struct {
		name    string
		pulls   string
		attests bool
	}{
		{name: "one open pull request on the branch", pulls: pull, attests: true},
		{name: "two open pull requests on the branch", pulls: pull + "," + strings.Replace(pull, `"number":7`, `"number":8`, 1)},
		{name: "no pull request", pulls: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
				{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[
					{"role":"implementer","claim":%[1]q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z"},
					{"role":"reviewer","claim":%[2]q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%[2]q,"role":"reviewer","session":%[3]q,"generation":1,"state":"launching","serving_generation":1,"served_entry":0}],
				"pull_requests":[%[4]s],
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"entry":1,"run":"ended","claim":%[1]q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","end_commit":%[5]q,"pr_repo":"acme/widgets","pr_number":7,
					"record":{"id":%[6]q,"type":"implementation","result":"passed","report":%[7]q,"session":"ses_implementer","endCommit":%[5]q}}]
			}`, implementer, reviewer, session, tc.pulls, head, implemented, handoff))}

			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.Uncounted })
			if i < 0 {
				t.Fatalf("the import opened no uncounted run of the review: %+v", source.Runs)
			}
			opened := source.Runs[i]
			wantHead, wantPull := "", 0
			if tc.attests {
				wantHead, wantPull = head, 7
			}
			if opened.ID(issue) != review || opened.StartCommit != wantHead || opened.PRNumber != wantPull {
				t.Fatalf("the import opened the review's run %s at %q on pull request %d, want %s at %q on %d",
					opened.ID(issue), opened.StartCommit, opened.PRNumber, review, wantHead, wantPull)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			attempt := findImportAttempt(imported.Attempts, review)
			if attempt == nil || !attempt.Current || len(attempt.Launches) != 1 || attempt.Launches[0].Session != session {
				t.Fatalf("the import's attempts are %+v, want the current review %s in session %s", imported.Attempts, review, session)
			}
			var wantInputs []dispatch.WorkflowInput
			if tc.attests {
				wantInputs = []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}
			}
			if !slices.Equal(attempt.Inputs, wantInputs) {
				t.Fatalf("the uncounted review has the inputs %+v, want %+v", attempt.Inputs, wantInputs)
			}
			if placement := attempt.Launches[0].Placement; placement == nil || placement.Revision != wantHead || placement.PullRequest != wantPull {
				t.Fatalf("the uncounted review's launch works at %+v, want revision %q on pull request %d", placement, wantHead, wantPull)
			}
		})
	}
}
