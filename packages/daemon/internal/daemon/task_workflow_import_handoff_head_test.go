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

// The phases table keeps one row per role, task and place. The import gives a passed run before the
// running one the head its phase row handed off only where that row is the one the run wrote: of the
// run's claim and entry, completed after the run started, and of the run's session and report where
// the row and the run both name one. A failed run takes no head.
func TestTaskWorkflowImportGivesAHandoffHeadOnlyToTheRunThatWroteIt(t *testing.T) {
	t.Parallel()
	const (
		implementer = "legion-trc0ff20-trc0ff20-1-implementer"
		session     = "ses_implementer_trc0ff20-1"
		head        = "7777777777777777777777777777777777777777"
	)
	row := func(claim string, entry int, completed, session, report string) string {
		return fmt.Sprintf(`{"role":"implementer","claim":%q,"entry":%d,"step_task":"a","step_place":1,"completed_at":"2026-12-27T%s:00Z",
			"handoff_commit":%q,"handoff_session":%q,"handoff_record":%q}`, claim, entry, completed, head, session, report)
	}
	for _, tc := range []struct {
		name, row, result, want string
	}{
		{name: "the row the run wrote", row: row(implementer, 1, "22:00", session, "rec-own"), result: "passed", want: head},
		{name: "a row of another claim", row: row(implementer+"-2", 1, "22:00", session, "rec-own"), result: "passed"},
		{name: "a row that completed before the run started", row: row(implementer, 1, "20:30", session, "rec-own"), result: "passed"},
		{name: "a row of another entry", row: row(implementer, 2, "22:00", session, "rec-own"), result: "passed"},
		{name: "a row of another session", row: row(implementer, 1, "22:00", "ses_other", "rec-own"), result: "passed"},
		{name: "a row of another report", row: row(implementer, 1, "22:00", session, "rec-other"), result: "passed"},
		{name: "a failed run", row: row(implementer, 1, "22:00", session, "rec-own"), result: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source store.LegacyTaskSource
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[%s],
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"entry":1,"run":"ended","claim":%q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","record":{"id":"run-1","type":"implementation","session":%q,"report":"rec-own",
					"result":%q,"ended_at":"2026-12-27T22:00:00Z"}}]
			}`, tc.row, implementer, session, tc.result)), &source); err != nil {
				t.Fatal(err)
			}
			runs := source.WithFinishedStepCommits(1).Runs
			if len(runs) != 1 || runs[0].EndCommit != tc.want || runs[0].Record.Result != tc.result {
				t.Fatalf("the runs are %+v, want one run that ends at %q with the result %q: the run of claim %s that started at 21:00 in the "+
					"session %s with the report rec-own takes the head only of the phase row %s", runs, tc.want, tc.result, implementer, session, tc.row)
			}
		})
	}
}

// No release kept a run's result in step_starts: a start wrote the run's record, and an end marked
// the run ended, with the commit it ended at from migration 20261208143936 on. The walk of the
// release before moved a task past a step only when the step passed. The import gives a counted run
// of a step the pass only when its task runs in the run's generation past the run's place, the run
// ended, the phase row of the run's role at that place is the one the run wrote, and the staged step
// at that place is not stopped. A run that breaks one of the five takes no pass. The case of the
// generation before stops the step in the import's generation, so the import adds no passed run of
// that generation at the place.
func TestTaskWorkflowImportGivesAPassOnlyToAStepItsTaskWentPast(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0FF21-1"
		implementer = "legion-trc0ff21-trc0ff21-1-implementer"
		head        = "8888888888888888888888888888888888888888"
		own         = "9999999999999999999999999999999999999999"
	)
	for _, tc := range []struct {
		name                      string
		generation, runGeneration int64
		position                  int
		state, claim, ended, want string
		stopped                   bool
	}{
		{name: "a step its task went past", generation: 1, runGeneration: 1, position: 2, state: "ended", claim: implementer, want: "passed"},
		{name: "a step its task was sent back to", generation: 1, runGeneration: 1, position: 1, state: "ended", claim: implementer},
		{name: "a step of the generation before that this one stopped", generation: 2, runGeneration: 1, position: 2, state: "ended",
			claim: implementer, stopped: true},
		{name: "a step of its generation that the staged steps stop", generation: 1, runGeneration: 1, position: 2, state: "ended",
			claim: implementer, stopped: true},
		{name: "a run left open", generation: 1, runGeneration: 1, position: 2, state: "open", claim: implementer},
		{name: "a step whose phase row another claim wrote", generation: 1, runGeneration: 1, position: 2, state: "ended", claim: implementer + "-2"},
		{name: "a step that kept the commit it ended at", generation: 1, runGeneration: 1, position: 2, state: "ended", claim: implementer, ended: own,
			want: "passed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source store.LegacyTaskSource
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":%d,"state":"running","running_kind":"step","position":%d,"step_wait":"","plan_version":1}],
				"phases":[{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
					"handoff_commit":%q}],
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":%d,"run":%q,"claim":%q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","end_commit":%q,
					"record":{"id":"run-1","task":"a","step":1,"kind":"step","role":"implementer","type":"implementation","agent":%q,
					"generation":%d,"started_at":"2026-12-27T21:00:00Z"}}]
			}`, tc.generation, tc.position, tc.claim, head, tc.runGeneration, tc.state, implementer, tc.ended, implementer, tc.runGeneration)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := source.ForImport(issue, tc.generation, json.RawMessage(fmt.Sprintf(`[
				{"id":"a","role":"implementer","type":"implementation","generation":%d,"legacy_task":"a","legacy_place":1,"stopped":%t},
				{"id":"converted-review","role":"reviewer","type":"review","generation":%d,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`, tc.generation, tc.stopped, tc.generation)))
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(imported.Runs, func(run store.LegacyTaskRun) bool { return run.Record.ID == "run-1" })
			if i < 0 || imported.Runs[i].Record.Result != tc.want || tc.ended != "" && imported.Runs[i].EndCommit != tc.ended {
				t.Fatalf("the import's runs are %+v, want the run run-1 with the result %q and the end commit %q kept: the task runs in generation %d "+
					"at position %d, the %s run of generation %d at place 1 is of claim %s, and the phase row there is of claim %s",
					imported.Runs, tc.want, tc.ended, tc.generation, tc.position, tc.state, tc.runGeneration, implementer, tc.claim)
			}
		})
	}
}

// The release before left task a at its review, step 2, after the implementer's step 1 ended. That
// release's start wrote the run's record with no result, and its end only marked the run ended. The
// import gives that run the pass, so the review attests it and starts at the commit the run ended
// at: the run's own where it kept one, else the head its phase row handed off. A phase row that
// failed, or that another claim wrote, gives no pass.
func TestTaskWorkflowImportGoesOnFromAnEndedStepItsTaskWentPast(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0FF1F-1"
		importID    = "6f1d2c3b-4a59-4e7d-8c06-1b2a3d4e5f60"
		implemented = "9a8b7c6d-5e4f-4a3b-9c2d-1e0f9a8b7c6d"
		implementer = "legion-trc0ff1f-trc0ff1f-1-implementer"
		reviewer    = "legion-trc0ff1f-trc0ff1f-1-reviewer"
		session     = "ses_reviewer_trc0ff1f-1"
		head        = "3333333333333333333333333333333333333333"
		own         = "4444444444444444444444444444444444444444"
	)
	opened := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: "step", Place: 2}, 0)
	for _, tc := range []struct {
		name                        string
		claim, verdict, ended, want string
	}{
		{name: "a run that kept no commit", claim: implementer, want: head},
		{name: "a run that kept the commit it ended at", claim: implementer, ended: own, want: own},
		{name: "a phase row that failed", claim: implementer, verdict: "fail"},
		{name: "a phase row of another claim", claim: "legion-trc0ff1f-trc0ff1f-1-implementer-2"},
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
					{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
					 "handoff_commit":%q,"verdict":%q},
					{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":0}],
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","end_commit":%q,
					"record":{"id":%q,"task":"a","step":1,"kind":"step","role":"implementer","type":"implementation","agent":%q,"generation":1,
					"started_at":"2026-12-27T21:00:00Z"}}]
			}`, tc.claim, head, tc.verdict, reviewer, reviewer, session, implementer, tc.ended, implemented, implementer))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			pass := findImportAttempt(imported.Attempts, implemented)
			if pass == nil {
				t.Fatalf("the import's attempts are %+v, want the implementer's attempt %s", imported.Attempts, implemented)
			}
			review := findImportAttempt(imported.Attempts, opened)
			if review == nil || !review.Current || len(review.Launches) != 1 || review.Launches[0].Placement == nil {
				t.Fatalf("the import's attempts are %+v, want the current review attempt %s with one placed launch", imported.Attempts, opened)
			}
			if tc.want == "" {
				if pass.Report != nil || len(review.Inputs) != 0 {
					t.Fatalf("the implementer's attempt %s reports %+v and the review has the inputs %+v, want no report and no input: "+
						"the phase row of claim %s (verdict %q) is not the record of the run of %s", implemented, pass.Report, review.Inputs, tc.claim, tc.verdict, implementer)
				}
				return
			}
			if pass.Report == nil || pass.Decision != "pass" || pass.Report.Facts.Verdict != "pass" || pass.Report.Facts.Commit != tc.want {
				t.Fatalf("the implementer's attempt %s reports %+v (decision %q), want the pass at %s: its task went past its step, and its phase row is the one it wrote",
					implemented, pass.Report, pass.Decision, tc.want)
			}
			if got := review.Launches[0].Placement.Revision; got != tc.want {
				t.Fatalf("the review the release before left running starts at %q, want %q, the commit the pass before it ended at", got, tc.want)
			}
			if want := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}; !slices.Equal(review.Inputs, want) {
				t.Fatalf("the review attempt %s has the inputs %+v, want %+v", opened, review.Inputs, want)
			}
		})
	}
}

// A release from migration 20261208143936 on kept the commit a run ended at, and its outbox can still
// hold the run's step record when that release stops. The import takes that record as the run's own,
// with its session and report, over the pass it gives a step its task went past.
func TestTaskWorkflowImportTakesThePendingRecordOfAStepItsTaskWentPast(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0FF22-1"
		implementer = "legion-trc0ff22-trc0ff22-1-implementer"
		session     = "ses_implementer_trc0ff22-1"
		handoff     = "5d6c7b8a-9e0f-4a1b-8c2d-3e4f5a6b7c8d"
		head        = "8888888888888888888888888888888888888888"
		own         = "9999999999999999999999999999999999999999"
	)
	var source store.LegacyTaskSource
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
		"phases":[{"role":"implementer","claim":%[1]q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
			"handoff_commit":%[2]q}],
		"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%[1]q,"role":"implementer",
			"started_at":"2026-12-27T21:00:00Z","end_commit":%[3]q,
			"record":{"id":"run-1","task":"a","step":1,"kind":"step","role":"implementer","type":"implementation","agent":%[1]q,
			"generation":1,"started_at":"2026-12-27T21:00:00Z"}}],
		"outbox":[{"id":7,"kind":"step_record","issue":%[4]q,"payload":{"id":"run-1","task":"a","step":1,"kind":"step","role":"implementer",
			"type":"implementation","agent":%[1]q,"generation":1,"started_at":"2026-12-27T21:00:00Z","ended_at":"2026-12-27T22:00:00Z",
			"result":"passed","endCommit":%[3]q,"session":%[5]q,"report":%[6]q}}]
	}`, implementer, head, own, issue, session, handoff)), &source); err != nil {
		t.Fatal(err)
	}
	imported, err := source.ForImport(issue, 1, json.RawMessage(`[
		{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
		{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
		 "needs":["a"],"attests":["a"]}
	]`))
	if err == nil {
		imported, err = imported.WithEndedReports(issue)
	}
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(imported.Runs, func(run store.LegacyTaskRun) bool { return run.Record.ID == "run-1" })
	if i < 0 {
		t.Fatalf("the import's runs are %+v, want the run run-1", imported.Runs)
	}
	if got := imported.Runs[i]; got.Record.Result != "passed" || got.Record.Session != session || got.Record.Report != handoff || got.EndCommit != own {
		t.Fatalf("the run run-1 holds %+v, want the step record its release left in the outbox: passed at %s in the session %s with the report %s",
			got, own, session, handoff)
	}
}
