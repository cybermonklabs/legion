package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	newer := source.Runs[0]
	newer.BlockID = "b-default"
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
	for _, tc := range []struct {
		name        string
		ends        []time.Time
		unpublished bool
		oldResult   bool
	}{
		{name: "published-without-any-retry"},
		{name: "retained-failure-not-yet-published", ends: []time.Time{exact}, unpublished: true},
		{name: "no-failure-on-either-side", unpublished: true, oldResult: true},
		{name: "single-exact-retry", ends: []time.Time{exact}},
		{name: "no-exact-retry", ends: []time.Time{otherEnd}, oldResult: true},
		{name: "exact-retry-first", ends: []time.Time{exact, otherEnd}},
		{name: "exact-retry-last", ends: []time.Time{otherEnd, exact}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]map[string]any, 0, len(tc.ends))
			for i, end := range tc.ends {
				rows = append(rows, map[string]any{
					"id": i + 1, "kind": "step_record", "issue": published.Issue,
					"payload": map[string]any{
						"id": published.ID, "task": published.Task, "step": published.Step, "kind": published.Kind,
						"role": published.Role, "agent": published.Agent, "generation": published.Generation,
						"started_at": published.StartedAt, "ended_at": end, "result": "failed", "endCommit": newer.EndCommit,
						"repo": newer.PRRepo, "pull_request": newer.PRNumber,
					},
				})
			}
			in := source
			var err error
			in.Outbox, err = json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			var steps []report.StepRecord
			if !tc.unpublished {
				steps = []report.StepRecord{published}
			}
			imported, err := convertTaskWorkflowReadingSteps(published.Issue, stage, twoGenerationTeam, in, nil,
				func() ([]report.StepRecord, error) { return steps, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			requireReason802HistoricalAttempt(t, imported.Attempts, older, tc.oldResult)
			if got := findImportAttempt(imported.Attempts, published.ID); got == nil || got.Report != nil || len(got.Launches) != 0 || got.Result {
				t.Fatalf("the published failure acquired imported authority or lost its attempt: %+v", got)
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
