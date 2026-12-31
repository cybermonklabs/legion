package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before kept no commit on a step's run (step_starts took start_commit and end_commit
// later), but the phase row that finished the step kept the head it handed off. The import gives a
// passed step before the running one that head as the commit it ended at. The review the release
// before left running then starts at that head and attests that pass.
func TestTaskWorkflowImportGivesAPassItsHandoffHead(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0FF1E-1"
		importID    = "b8e2a5d1-3c47-4f6e-9a12-5d0c8e7f3b24"
		firstPass   = "c6b2f46a-78fb-4876-adbb-73aac1a8774f"
		implemented = "4e9c1a7b-2d58-4c3f-8b61-0a7e5d9f2c13"
		implementer = "legion-trc0ff1e-trc0ff1e-1-implementer"
		reviewer    = "legion-trc0ff1e-trc0ff1e-1-reviewer"
		session     = "ses_reviewer_trc0ff1e-1"
		head        = "3333333333333333333333333333333333333333"
		other       = "4444444444444444444444444444444444444444"
	)
	opened := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: "step", Place: 2}, 0)
	attested := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}
	for _, tc := range []struct {
		name                              string
		ended, recorded, handoff, verdict string
		want                              string
		inputs                            bool
		sentBack                          bool
		wantInputs                        []dispatch.WorkflowInput
	}{
		{name: "a pass whose phase row kept its head", handoff: head, want: head, inputs: true, wantInputs: attested},
		{name: "a retry whose phase row kept its head", handoff: head, want: head, inputs: true, wantInputs: attested, sentBack: true},
		{name: "a pass whose run kept its own commit", ended: other, handoff: head, want: other, inputs: true, wantInputs: attested},
		{name: "a pass whose record kept its own commit", recorded: other, handoff: head, want: other, inputs: true, wantInputs: attested},
		{name: "a pass whose phase row failed", handoff: head, verdict: "fail"},
		{name: "a pass whose phase row kept no head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			starts := 1
			var earlier string
			if tc.sentBack {
				starts = 2
				earlier = fmt.Sprintf(`,{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"implementer",
					"started_at":"2026-12-27T19:00:00Z","record":{"id":%q,"type":"implementation","session":"ses_implementer_trc0ff1e-1",
					"result":"passed","ended_at":"2026-12-27T20:00:00Z"}}`, implementer, firstPass)
			}
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
				{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[
					{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
					 "handoff_commit":%q,"verdict":%q},
					{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":0}],
				"runs":[{"task":"a","kind":"step","place":1,"starts":%d,"generation":1,"run":"ended","claim":%q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","end_commit":%q,
					"record":{"id":%q,"type":"implementation","session":"ses_implementer_trc0ff1e-1","result":"passed","ended_at":"2026-12-27T22:00:00Z",
					"endCommit":%q}}%s]
			}`, implementer, tc.handoff, tc.verdict, reviewer, reviewer, session, starts, implementer, tc.ended, implemented, tc.recorded, earlier))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			pass := findImportAttempt(imported.Attempts, implemented)
			if pass == nil || pass.Report == nil {
				t.Fatalf("the import's attempts are %+v, want the implementer's pass %s with its report", imported.Attempts, implemented)
			}
			if pass.Report.Facts.Commit != tc.want {
				t.Fatalf("the implementer's pass %s reports the commit %q, want %q: the phase row that finished it kept %q (verdict %q), its run %q, its record %q",
					implemented, pass.Report.Facts.Commit, tc.want, tc.handoff, tc.verdict, tc.ended, tc.recorded)
			}
			if tc.sentBack {
				first := findImportAttempt(imported.Attempts, firstPass)
				if first == nil || first.Report == nil {
					t.Fatalf("the import's attempts are %+v, want the first pass %s with its report", imported.Attempts, firstPass)
				}
				if got := first.Report.Facts.Commit; got != "" {
					t.Fatalf("the first pass reports the retry's handoff commit %q, want an empty commit", got)
				}
			}
			review := findImportAttempt(imported.Attempts, opened)
			if review == nil || !review.Current || len(review.Launches) != 1 || review.Launches[0].Placement == nil {
				t.Fatalf("the import's attempts are %+v, want the current review attempt %s with one placed launch", imported.Attempts, opened)
			}
			if got := review.Launches[0].Placement.Revision; got != tc.want {
				t.Fatalf("the review the release before left running starts at %q, want %q, the head the pass before it ended at", got, tc.want)
			}
			if tc.inputs && !slices.Equal(review.Inputs, tc.wantInputs) {
				t.Fatalf("the review attempt %s has the inputs %+v, want %+v: Dispatch lets a kept launch go on only with the inputs its plan names",
					opened, review.Inputs, tc.wantInputs)
			}
		})
	}
}

// A run at a running task's position is the step the import goes on with, not a pass before it: the
// import gives it no head from its phase row, even when it ended passed and its row kept a head.
func TestTaskWorkflowImportGivesNoHandoffHeadToARunAtThePosition(t *testing.T) {
	t.Parallel()
	const (
		implementer = "legion-trc0ff1e-trc0ff1e-2-implementer"
		reviewer    = "legion-trc0ff1e-trc0ff1e-2-reviewer"
		head        = "3333333333333333333333333333333333333333"
		reviewed    = "5555555555555555555555555555555555555555"
	)
	var source store.LegacyTaskSource
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
		"phases":[
			{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z","handoff_commit":%q},
			{"role":"reviewer","claim":%q,"entry":0,"step_task":"a","step_place":2,"completed_at":"2026-12-27T23:30:00Z","handoff_commit":%q}],
		"runs":[
			{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"implementer",
			 "started_at":"2026-12-27T21:00:00Z","record":{"result":"passed","ended_at":"2026-12-27T22:00:00Z"}},
			{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"reviewer",
			 "started_at":"2026-12-27T23:00:00Z","record":{"result":"passed","ended_at":"2026-12-27T23:30:00Z"}}]
	}`, implementer, head, reviewer, reviewed, implementer, reviewer)), &source); err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for _, run := range source.WithFinishedStepCommits(1).Runs {
		got[run.Place] = run.EndCommit
	}
	if want := map[int]string{1: head, 2: ""}; !maps.Equal(got, want) {
		t.Fatalf("the runs end at the commits %v by their place, want %v: the pass before the task's position 2 takes the head its phase row handed off, and the run at the position takes none",
			got, want)
	}
}
