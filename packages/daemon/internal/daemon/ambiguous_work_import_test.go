package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestAmbiguousNewerCompletionKeepsAnOlderPassOnlyAsHistory(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	stage.Tasks = json.RawMessage(`[
		{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
	]`)
	source.Tasks[0].BlockID, source.Tasks[1].BlockID = "b-default", "b-default"
	source.Tasks[0].PassedHead = ""
	newer, planner := source.Runs[0], source.Runs[1]
	newer.BlockID, planner.BlockID = "b-default", "b-default"
	older := reason802OlderRuns(newer)[0]
	newer.State = "ended"
	newer.Claim = "generation-three-implementer"
	newer.StartedAt = new(time.Unix(1, 0).UTC())
	newer.Record.Result, newer.Record.EndCommit, newer.Record.Report, newer.Record.Session = "", "", "", ""
	newer.Record.EndedAt = nil
	source.Runs = []store.LegacyTaskRun{older, planner, newer}
	source.Tasks = append(source.Tasks, store.LegacyTaskState{
		Task: twoGenerationTask, BlockID: "b-default", Generation: 2, State: "done", PassedHead: older.EndCommit,
	})
	if newer.StartedAt == nil || !newer.Counted() || newer.Role != "implementer" || newer.EndCommit == "" {
		t.Fatalf("fixture lacks a counted ended generation 3 implementation: %+v", newer)
	}
	newerID := newer.ID(twoGenerationIssue)
	type completion struct {
		endOffset time.Duration
		claim     string
	}
	first := completion{time.Second, newer.Claim}
	second := completion{time.Second + time.Microsecond, newer.Claim}
	unrelated := completion{time.Second, "another-implementation-claim"}
	for _, tc := range []struct {
		name  string
		rows  []completion
		older bool
	}{
		{name: "without-newer-completion", older: true},
		{name: "single-first-completion", rows: []completion{first}},
		{name: "single-second-completion", rows: []completion{second}},
		{name: "identical-retry", rows: []completion{first, first}},
		{name: "conflicting-end-times", rows: []completion{first, second}},
		{name: "conflicting-end-times-reversed", rows: []completion{second, first}},
		{name: "unrelated-author-alone", rows: []completion{unrelated}, older: true},
		{name: "matching-and-unrelated-author", rows: []completion{first, unrelated}},
		{name: "matching-and-unrelated-author-reversed", rows: []completion{unrelated, first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]map[string]any, 0, len(tc.rows))
			for i, written := range tc.rows {
				rows = append(rows, map[string]any{
					"id": 1 + i, "kind": "step_record", "issue": twoGenerationIssue,
					"payload": map[string]any{
						"id": newerID, "task": newer.Task, "step": newer.Place, "kind": newer.Kind,
						"role": newer.Role, "agent": written.claim, "generation": newer.Generation,
						"started_at": newer.StartedAt, "ended_at": newer.StartedAt.Add(written.endOffset),
						"result": "failed", "endCommit": newer.EndCommit,
						"repo": newer.PRRepo, "pull_request": newer.PRNumber,
					},
				})
			}
			outbox, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			input := source
			input.Outbox = outbox
			imported, err := convertTaskWorkflow(twoGenerationIssue, stage, twoGenerationTeam, input, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := findImportAttempt(imported.Attempts, newerID); got != nil {
				t.Fatalf("the completion without a handoff created an imported attempt: %+v", got)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, older, tc.older)
		})
	}
}

func TestPublishedFailureWithAnExactRetryKeepsAnOlderPassOnlyAsHistory(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	stage.Generation = 3
	stage.Tasks = json.RawMessage(`[
		{"id":"default","block_id":"b-default","role":"implementer","generation":3,"legacy_task":"default","legacy_place":1,"merges":true}
	]`)
	newer, planner := source.Runs[0], source.Runs[1]
	newer.BlockID = "b-default"
	planner.BlockID = newer.BlockID
	older := reason802OlderRuns(newer)[0]
	newer.State, newer.Claim = "ended", "implementation-claim"
	newer.StartedAt = new(time.Unix(1, 0).UTC())
	newer.Record.Result, newer.Record.EndCommit, newer.Record.Report, newer.Record.Session = "", "", "", ""
	source.Runs = []store.LegacyTaskRun{older, newer}
	source.Tasks = []store.LegacyTaskState{
		{Task: older.Task, BlockID: older.BlockID, Generation: older.Generation, State: "done", PassedHead: older.EndCommit},
		{Task: newer.Task, BlockID: newer.BlockID, Generation: newer.Generation, State: "running"},
	}
	published := report.StepRecord{
		ID: newer.ID(twoGenerationIssue), Issue: twoGenerationIssue, Task: newer.Task,
		Step: newer.Place, Kind: newer.Kind, Role: newer.Role, Agent: newer.Claim,
		Generation: newer.Generation, StartedAt: newer.StartedAt,
		EndedAt: new(newer.StartedAt.Add(time.Second)), Result: "failed",
		Repo: &newer.PRRepo, PullRequest: &newer.PRNumber,
	}
	exact := *published.EndedAt
	otherEnd := exact.Add(time.Microsecond)
	const previousRepo = "example/previous-name"
	for _, tc := range []struct {
		name            string
		ends            []time.Time
		unpublished     bool
		oldResult       bool
		retryRepo       string
		retryPullDiff   int
		confirmRename   bool
		earlier         bool
		publishedPass   bool
		wrongStepAuthor bool
		retainedPass    bool
		noRunCommit     bool
	}{
		{name: "published-without-any-retry"},
		{name: "earlier-published-without-any-retry", earlier: true},
		{name: "earlier-published-failure-without-run-commit", earlier: true, noRunCommit: true},
		{name: "earlier-retained-failure-without-run-commit", earlier: true, noRunCommit: true, unpublished: true, ends: []time.Time{exact}},
		{name: "earlier-exact-retry-without-run-commit", earlier: true, noRunCommit: true, ends: []time.Time{exact}},
		{name: "earlier-wrong-time-retry-without-run-commit", earlier: true, noRunCommit: true, ends: []time.Time{otherEnd}, oldResult: true},
		{name: "earlier-unattributed-step-without-run-commit", earlier: true, noRunCommit: true, wrongStepAuthor: true, oldResult: true},
		{name: "earlier-pass-without-run-commit", earlier: true, noRunCommit: true, publishedPass: true, oldResult: true},
		{name: "earlier-retained-pass-disagrees-with-published-failure", ends: []time.Time{exact}, earlier: true, retainedPass: true},
		{name: "earlier-published-with-exact-retry", ends: []time.Time{exact}, earlier: true},
		{name: "earlier-published-with-wrong-time-retry", ends: []time.Time{otherEnd}, earlier: true, oldResult: true},
		{name: "retained-failure-with-published-pass", ends: []time.Time{exact}, publishedPass: true},
		{name: "retained-failure-with-unrelated-published-step", ends: []time.Time{exact}, wrongStepAuthor: true},
		{name: "unrelated-published-step-without-retained-failure", wrongStepAuthor: true, oldResult: true},
		{name: "earlier-unrelated-published-step-without-retained-failure", earlier: true, wrongStepAuthor: true, oldResult: true},
		{name: "retained-failure-not-yet-published", ends: []time.Time{exact}, unpublished: true},
		{name: "retained-failure-across-confirmed-rename", ends: []time.Time{exact}, unpublished: true, retryRepo: previousRepo, confirmRename: true},
		{name: "earlier-retained-failure-across-confirmed-rename", ends: []time.Time{exact}, unpublished: true, retryRepo: previousRepo, confirmRename: true, earlier: true},
		{name: "earlier-conflicting-failure-across-confirmed-rename", ends: []time.Time{exact, otherEnd}, unpublished: true, retryRepo: previousRepo, confirmRename: true, earlier: true},
		{name: "retained-failure-with-unconfirmed-repo", ends: []time.Time{exact}, unpublished: true, retryRepo: previousRepo, oldResult: true},
		{name: "retained-failure-at-a-different-pull", ends: []time.Time{exact}, unpublished: true, retryRepo: previousRepo, retryPullDiff: 1, confirmRename: true, oldResult: true},
		{name: "no-failure-on-either-side", unpublished: true, oldResult: true},
		{name: "single-exact-retry", ends: []time.Time{exact}},
		{name: "no-exact-retry", ends: []time.Time{otherEnd}, oldResult: true},
		{name: "exact-retry-first", ends: []time.Time{exact, otherEnd}},
		{name: "exact-retry-last", ends: []time.Time{otherEnd, exact}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := newer
			if tc.noRunCommit {
				run.EndCommit = ""
			}
			retryRepo := newer.PRRepo
			if tc.retryRepo != "" {
				retryRepo = tc.retryRepo
			}
			rows := make([]map[string]any, 0, len(tc.ends))
			for i, end := range tc.ends {
				payload := map[string]any{
					"id": published.ID, "task": published.Task, "step": published.Step, "kind": published.Kind,
					"role": published.Role, "agent": published.Agent, "generation": published.Generation,
					"started_at": published.StartedAt, "ended_at": end, "result": "failed",
					"repo": retryRepo, "pull_request": newer.PRNumber + tc.retryPullDiff,
				}
				if run.EndCommit != "" {
					payload["endCommit"] = run.EndCommit
				}
				if tc.retainedPass {
					payload["result"], payload["report"], payload["session"] = "passed", twoGenerationSecondReport, twoGenerationSecondSession
				}
				rows = append(rows, map[string]any{
					"id": i + 1, "kind": "step_record", "issue": published.Issue, "payload": payload,
				})
			}
			in := source
			in.Runs = []store.LegacyTaskRun{older, run}
			selected := stage
			if tc.earlier {
				selected.Generation = 4
				selected.Tasks = json.RawMessage(`[
					{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
				]`)
				in.Runs = append(in.Runs, planner)
				in.Tasks = append(in.Tasks, store.LegacyTaskState{
					Task: planner.Task, BlockID: planner.BlockID, Generation: planner.Generation, State: "running",
				})
				if tc.retainedPass {
					in.Tasks[1].State, in.Tasks[1].PassedHead = "done", newer.EndCommit
				}
			}
			var err error
			in.Outbox, err = json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			var steps []report.StepRecord
			if !tc.unpublished {
				step := published
				if tc.publishedPass {
					step.Result, step.EndCommit = "passed", &newer.EndCommit
				}
				if tc.wrongStepAuthor {
					step.Agent = "different-implementation-claim"
				}
				steps = []report.StepRecord{step}
			}
			imported, err := convertTaskWorkflowReadingSteps(published.Issue, selected, twoGenerationTeam, in, nil,
				func() ([]report.StepRecord, error) { return steps, nil },
				func(from, to string) bool { return tc.confirmRename && from == previousRepo && to == newer.PRRepo })
			if err != nil {
				t.Fatal(err)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, older, tc.oldResult)
			got := findImportAttempt(imported.Attempts, published.ID)
			if got == nil && !tc.earlier {
				t.Fatal("lost the current failed attempt")
			}
			if got != nil && (got.Report != nil || len(got.Launches) != 0 || got.Result) {
				t.Fatalf("the failed work acquired imported authority: %+v", got)
			}
		})
	}
}

func TestAnUnrelatedEarlierStepCannotRefuseTaskImport(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	stage.Tasks = json.RawMessage(`[
		{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
	]`)
	unrelated, planner := source.Runs[0], source.Runs[1]
	planner.BlockID = "b-default"
	older := reason802OlderRuns(unrelated)[0]
	older.BlockID, unrelated.BlockID = "b-default", "b-previous"
	unrelated.State, unrelated.Claim = "ended", "previous-block-implementer"
	unrelated.StartedAt = new(time.Unix(1, 0).UTC())
	unrelated.Record.Result, unrelated.Record.EndCommit, unrelated.Record.Report, unrelated.Record.Session = "", "", "", ""
	source.Runs = []store.LegacyTaskRun{older, unrelated, planner}
	source.Tasks = []store.LegacyTaskState{
		{Task: older.Task, BlockID: older.BlockID, Generation: older.Generation, State: "done", PassedHead: older.EndCommit},
		{Task: unrelated.Task, BlockID: unrelated.BlockID, Generation: unrelated.Generation, State: "done"},
		{Task: planner.Task, BlockID: planner.BlockID, Generation: planner.Generation, State: "running"},
	}
	step := report.StepRecord{
		ID: unrelated.ID(twoGenerationIssue), Issue: twoGenerationIssue, Task: unrelated.Task,
		Step: unrelated.Place, Kind: unrelated.Kind, Role: unrelated.Role, Agent: unrelated.Claim,
		Generation: unrelated.Generation, StartedAt: unrelated.StartedAt,
		EndedAt: new(unrelated.StartedAt.Add(time.Second)), Result: "failed",
		EndCommit: &unrelated.EndCommit, Repo: new("example/previous-name"), PullRequest: &unrelated.PRNumber,
	}
	imported, err := convertTaskWorkflowReadingSteps(step.Issue, stage, twoGenerationTeam, source, nil,
		func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireReason802HistoricalAttempt(t, imported.Attempts, older, true)
	if got := findImportAttempt(imported.Attempts, step.ID); got != nil {
		t.Fatalf("import added an attempt on a different block: %+v", got)
	}

	unrelated.BlockID = older.BlockID
	source.Runs[1] = unrelated
	source.Tasks[1].BlockID = older.BlockID
	readSteps := func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil }
	if _, err := convertTaskWorkflowReadingSteps(step.Issue, stage, twoGenerationTeam, source, nil, readSteps, nil); err == nil {
		t.Fatal("a different repository on the selected block was accepted without a confirmed rename")
	}
	imported, err = convertTaskWorkflowReadingSteps(step.Issue, stage, twoGenerationTeam, source, nil, readSteps,
		func(from, to string) bool { return from == "example/previous-name" && to == twoGenerationRepository })
	if err != nil {
		t.Fatal(err)
	}
	requireReason802HistoricalAttempt(t, imported.Attempts, older, false)
	if got := findImportAttempt(imported.Attempts, step.ID); got != nil {
		t.Fatalf("the confirmed failed Step acquired an unproved report or launch: %+v", got)
	}
}

func TestImportFollowsTheOriginalBlockAcrossTaskRename(t *testing.T) {
	t.Parallel()
	const originalBlock = "b-implementation"
	for _, tc := range []struct {
		name         string
		selectedTask string
		failureBlock string
		wantStanding bool
	}{
		{name: "earlier-pass-follows-task-rename", selectedTask: "renamed", wantStanding: true},
		{name: "renamed-failure-supersedes-older-pass", selectedTask: "default", failureBlock: originalBlock},
		{name: "failure-on-a-different-block-does-not-supersede", selectedTask: "default", failureBlock: "b-other", wantStanding: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage, source := twoGenerationSource(t, twoGenerationPassedHead)
			tasks, err := json.Marshal([]map[string]any{
				{"id": tc.selectedTask, "legacy_task": tc.selectedTask, "block_id": originalBlock,
					"legacy_place": 1, "role": "planner", "generation": 4, "merges": true},
			})
			if err != nil {
				t.Fatal(err)
			}
			stage.Tasks = tasks
			newer, planner := source.Runs[0], source.Runs[1]
			planner.Task, planner.BlockID = tc.selectedTask, originalBlock
			older := reason802OlderRuns(newer)[0]
			older.BlockID = originalBlock
			source.Runs = []store.LegacyTaskRun{older, planner}
			source.Tasks = []store.LegacyTaskState{
				{Task: older.Task, BlockID: originalBlock, Generation: older.Generation, State: "done", PassedHead: older.EndCommit},
				{Task: planner.Task, BlockID: originalBlock, Generation: planner.Generation, State: "running"},
			}
			var steps []report.StepRecord
			if tc.failureBlock != "" {
				newer.Task, newer.BlockID, newer.State = "renamed", tc.failureBlock, "ended"
				newer.Claim, newer.StartedAt = "subsequent-implementer", new(time.Unix(1, 0).UTC())
				newer.Record.Result, newer.Record.EndCommit, newer.Record.Report, newer.Record.Session = "", "", "", ""
				source.Runs = append(source.Runs, newer)
				source.Tasks = append(source.Tasks, store.LegacyTaskState{
					Task: newer.Task, BlockID: newer.BlockID, Generation: newer.Generation, State: "done",
				})
				steps = []report.StepRecord{{
					ID: newer.ID(twoGenerationIssue), Issue: twoGenerationIssue, Task: "renamed",
					Step: newer.Place, Kind: "step", Role: "implementer", Agent: newer.Claim,
					Generation: newer.Generation, StartedAt: newer.StartedAt, EndedAt: new(newer.StartedAt.Add(time.Second)),
					Result: "failed", EndCommit: &newer.EndCommit, Repo: &newer.PRRepo, PullRequest: &newer.PRNumber,
				}}
			}
			input, err := convertTaskWorkflowReadingSteps(twoGenerationIssue, stage, twoGenerationTeam, source, nil,
				func() ([]report.StepRecord, error) { return steps, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(input.Plan.Tasks) != 1 || input.Plan.Tasks[0].ID != tc.selectedTask || input.Plan.Tasks[0].BlockID != originalBlock {
				t.Fatalf("the selected task lost its original block: %+v", input.Plan.Tasks)
			}
			got := findImportAttempt(input.Attempts, older.Record.ID)
			if got == nil || got.Task != tc.selectedTask || got.LegacyTask != "default" || got.Current || got.Result != tc.wantStanding {
				t.Fatalf("older attempt: %+v, want original legacy identity and standing=%v on task %s", got, tc.wantStanding, tc.selectedTask)
			}
			if got.Report == nil || got.Report.HandoffID != older.Record.Report || got.Report.Commit != older.EndCommit ||
				got.Report.Session != older.Record.Session || got.Report.PullRequest == nil ||
				got.Report.PullRequest.Repository != older.PRRepo || got.Report.PullRequest.Number != older.PRNumber {
				t.Fatalf("older trial lost the original report: %+v", got.Report)
			}
		})
	}
}

func TestConfirmedRepositoryRenameKeepsOriginalHistoricalReportPull(t *testing.T) {
	t.Parallel()
	stage, source := twoGenerationSource(t, twoGenerationPassedHead)
	stage.Tasks = json.RawMessage(`[
		{"id":"default","block_id":"b-default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1,"merges":true}
	]`)
	earlier, planner := source.Runs[0], source.Runs[1]
	earlier.BlockID, planner.BlockID = "b-default", "b-default"
	source.Tasks[0].BlockID, source.Tasks[1].BlockID = "b-default", "b-default"
	earlier.Claim, earlier.StartedAt = "earlier-implementer", new(time.Unix(1, 0).UTC())
	earlier.State = "ended"
	const previousRepo = "example/previous-name"
	want := earlier
	want.PRRepo = previousRepo
	earlier.Record.Result, earlier.Record.EndCommit, earlier.Record.Report, earlier.Record.Session = "", "", "", ""
	source.Runs = []store.LegacyTaskRun{earlier, planner}
	step := report.StepRecord{
		ID: earlier.ID(twoGenerationIssue), Issue: twoGenerationIssue, Task: earlier.Task, Step: earlier.Place,
		Kind: earlier.Kind, Role: earlier.Role, Agent: earlier.Claim, Generation: earlier.Generation,
		StartedAt: earlier.StartedAt, EndedAt: new(earlier.StartedAt.Add(time.Second)), Result: "passed",
		EndCommit: &earlier.EndCommit, Repo: new(previousRepo), PullRequest: &earlier.PRNumber,
		Report: new(twoGenerationReport), Session: twoGenerationWorkSession,
	}
	binding := store.LegacyTaskBinding{Run: step.ID, Number: 1, Claim: earlier.Claim, Session: step.Session,
		ID: "b5e3cb79-250a-4d1c-aa0e-5c59f29b2477", Given: true}
	input, err := convertTaskWorkflowReadingSteps(step.Issue, stage, twoGenerationTeam, source, []store.LegacyTaskBinding{binding},
		func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil },
		func(from, to string) bool { return from == previousRepo && to == earlier.PRRepo })
	if err != nil {
		t.Fatal(err)
	}
	requireReason802HistoricalAttempt(t, input.Attempts, want, true)
	got := findImportAttempt(input.Attempts, step.ID)
	if len(got.Launches) != 1 || got.Launches[0].BindingID != binding.ID || got.Launches[0].Placement == nil ||
		got.Launches[0].Placement.Repository != previousRepo || got.Launches[0].Placement.PullRequest != twoGenerationPull {
		t.Fatalf("historical launch lost its original pull or binding: %+v", got.Launches)
	}
}
