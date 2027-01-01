package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// A phases row written before migration 20261207052831_step_runs keeps its old entry, because the
// daemon no longer writes a worker's entry to it, while its place runs again at the next entry in the
// same generation. The later round completed the row: the import passes that round at the head the
// row handed off, passes no replaced round, and the next step attests the later round.
func TestTheImportPassesTheRoundThatCompletedAPhaseRowKeptAtAnOlderEntry(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-73"
		round1 = "0b5a3c1e-1111-4a6b-8c2d-000000000001"
		round2 = "0b5a3c1e-2222-4a6b-8c2d-000000000002"
		next   = "0b5a3c1e-3333-4a6b-8c2d-000000000003"
		h2     = "e322e40000000000000000000000000000000002"
	)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fac", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"]}
		]`),
		Legacy: json.RawMessage(`{
			"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
			"runs":[
				{"task":"a","kind":"step","place":1,"generation":1,"starts":1,"entry":2,"run":"ended","role":"implementer","claim":"builder",
					"started_at":"2026-12-30T08:00:00Z","record":{"id":"` + round1 + `"}},
				{"task":"a","kind":"step","place":1,"generation":1,"starts":2,"entry":3,"run":"ended","role":"implementer","claim":"builder",
					"started_at":"2026-12-30T09:00:00Z","record":{"id":"` + round2 + `"}},
				{"task":"a","kind":"step","place":2,"generation":1,"starts":1,"entry":4,"run":"open","role":"tester","claim":"checker",
					"started_at":"2026-12-30T12:00:00Z","record":{"id":"` + next + `"}}],
			"phases":[{"step_task":"a","step_place":1,"entry":2,"role":"implementer","claim":"builder",
				"handoff_commit":"` + h2 + `","completed_at":"2026-12-30T10:00:00Z"}]
		}`),
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, attempt := range imported.Attempts {
		if attempt.Task != "a.1" {
			continue
		}
		commit := ""
		if attempt.Report != nil {
			commit = attempt.Report.Facts.Commit
		}
		got[attempt.ID] = attempt.Decision + "@" + commit
	}
	if got[round2] != "pass@"+h2 || strings.HasPrefix(got[round1], "pass") {
		t.Fatalf("the attempts of a.1 import as %v, want round 2 %s passed at %s and round 1 %s not passed: round 2 (entry 3) completed "+
			"the row that kept entry 2", got, round2, h2, round1)
	}
	attempt := findImportAttempt(imported.Attempts, next)
	var inputs []string
	if attempt != nil {
		for _, input := range attempt.Inputs {
			inputs = append(inputs, input.Attempt)
		}
	}
	if want := []string{round2}; attempt == nil || !slices.Equal(inputs, want) {
		t.Fatalf("the next step %s has the inputs %v, want %v, the round that completed the row", next, inputs, want)
	}
}
