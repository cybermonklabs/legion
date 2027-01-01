package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"
)

// From migration 20261207052831_step_runs on, the daemon no longer writes a worker's entry to its
// phases row: the entry is on the run. A row written before the store took that migration keeps its
// old entry e while its place runs again at e+1 in the same generation, and the later round completes
// the row. The row is the later round's: the import gives that round the pass, the head the row
// handed off, and, for a tester, the row as its archived report, and gives the replaced round none.
// A row kept at a later entry than a round is never that round's: an open round with no report takes
// no archived report from it, also where no later round is left in the runs.
func TestAPhaseRowKeptAtAnOlderEntryIsTheRoundThatCompletedIt(t *testing.T) {
	t.Parallel()
	t1, t2, t3 := time.Unix(1, 0), time.Unix(2, 0), time.Unix(3, 0)
	rounds := func(role, claim string, s LegacyTaskSource) LegacyTaskSource {
		for i, start := range []*time.Time{&t1, &t2} {
			run := LegacyTaskRun{Generation: 1, Task: "a", Kind: "step", Place: 2, Starts: int64(i + 1), Entry: int64(i + 2),
				Claim: claim, Role: role, State: "ended", StartedAt: start}
			run.Record.ID = fmt.Sprint("run", i+1)
			s.Runs = append(s.Runs, run)
		}
		return s
	}
	tasks := []LegacyTaskState{{Task: "a", Generation: 1, State: "running", RunningKind: "step", Position: 4}}
	t.Run("the pass and the handed-off head", func(t *testing.T) {
		t.Parallel()
		src := rounds("implementer", "impl", LegacyTaskSource{Tasks: tasks,
			Phases: []LegacyTaskPhaseReport{{Task: "a", Place: 2, Entry: 2, Role: "implementer", Claim: "impl", Commit: "h2", CompletedAt: &t3}}})
		got := map[string]string{}
		for _, run := range passTheRounds(t, src).WithFinishedStepCommits(1).Runs {
			got[run.Record.ID] = run.Record.Result + "@" + run.EndCommit
		}
		if want := map[string]string{"run1": "@", "run2": "passed@h2"}; !maps.Equal(got, want) {
			t.Fatalf("the rounds of place 2 import as %v, want %v: round 2 (entry 3, started at 2) completed at 3 the row that kept entry 2", got, want)
		}
	})
	t.Run("a tester's archived report", func(t *testing.T) {
		t.Parallel()
		src := rounds("tester", "check", LegacyTaskSource{Tasks: tasks,
			Phases: []LegacyTaskPhaseReport{{Task: "a", Place: 2, Entry: 2, Role: "tester", Claim: "check", Session: "ses-2", Commit: "h2",
				Verdict: "pass", Handoff: "rec-2", Version: 1, CompletedAt: &t3}}})
		for i := range src.Runs {
			ended := src.Runs[i].StartedAt.Add(time.Second / 2)
			src.Runs[i].EndCommit = fmt.Sprint("h", i+1)
			src.Runs[i].Record.Session, src.Runs[i].Record.Report = fmt.Sprint("ses-", i+1), fmt.Sprint("rec-", i+1)
			src.Runs[i].Record.Result, src.Runs[i].Record.EndedAt = "passed", &ended
		}
		kept := src.ArchivedPhaseReport("LEGION-1", src.Runs[1], LegacyTaskBinding{Run: "run2", Number: 2, Claim: "check", Session: "ses-2"})
		if kept == nil || kept.Handoff != "rec-2" {
			t.Fatalf("the archived report of round 2 (entry 3, ended at h2 with rec-2) is %+v, want the row rec-2 that kept entry 2", kept)
		}
	})
	t.Run("an open round and a row kept at a later entry", func(t *testing.T) {
		t.Parallel()
		run := LegacyTaskRun{Generation: 1, Task: "a", Kind: "step", Place: 2, Starts: 1, Entry: 2,
			Claim: "check", Role: "tester", State: "open", StartedAt: &t1}
		run.Record.ID = "run1"
		src := LegacyTaskSource{Tasks: tasks, Runs: []LegacyTaskRun{run},
			Phases: []LegacyTaskPhaseReport{{Task: "a", Place: 2, Entry: 3, Role: "tester", Claim: "check", Session: "ses-1", Commit: "h3",
				Verdict: "pass", Handoff: "rec-3", Version: 1, CompletedAt: &t3}}}
		if kept := src.ArchivedPhaseReport("LEGION-1", run, LegacyTaskBinding{Run: "run1", Number: 1, Claim: "check", Session: "ses-1"}); kept != nil {
			t.Fatalf("the archived report of the open round 1 (entry 2, no report) is %+v, want none: the row kept entry 3, a later round's", kept)
		}
	})
}

func passTheRounds(t *testing.T, s LegacyTaskSource) LegacyTaskSource {
	t.Helper()
	s, err := s.WithPassedSteps("LEGION-1", 1, json.RawMessage("[]"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}
