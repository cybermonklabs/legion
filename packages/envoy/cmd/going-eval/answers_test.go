package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/eval"
)

func TestEachCheckFailsForItsOwnReasonOnARealAnswerBrokenOnPurpose(t *testing.T) {
	tasks, err := eval.LoadTasks(eval.Files)
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile("testdata/control.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]answerRun{}
	for _, line := range strings.Split(strings.TrimSpace(string(saved)), "\n") {
		var run answerRun
		if err := json.Unmarshal([]byte(line), &run); err != nil {
			t.Fatal(err)
		}
		runs[run.Task] = run
	}
	byID := func(id string) eval.Task {
		at := slices.IndexFunc(tasks, func(task eval.Task) bool { return task.ID == id })
		if at < 0 {
			t.Fatalf("no task %s", id)
		}
		return tasks[at]
	}
	for _, id := range []string{"find-01", "answer-01", "status-01", "chart-01"} {
		run := runs[id]
		if failures := grade(byID(id), checks[id], run.Answer, run.Blocks); len(failures) != 0 {
			t.Errorf("the real answer to %s fails %v, want it to pass", id, failures)
		}
	}
	repeats := runs["chart-06"]
	want := []string{"writes the row bug=14 of its table or chart again", "writes the row settings=1 of its table or chart again"}
	if failures := grade(byID("chart-06"), checks["chart-06"], repeats.Answer, repeats.Blocks); !slices.Equal(failures, want) {
		t.Errorf("the real answer to chart-06 that writes two rows of its table again fails %q, want %q", failures, want)
	}
	shown, _, _ := strings.Cut(repeats.Answer, " **bug**")
	if failures := grade(byID("chart-06"), checks["chart-06"], shown, repeats.Blocks); len(failures) != 0 {
		t.Errorf("that answer without the sentence that writes the rows fails %v, want it to pass", failures)
	}
	for _, broken := range []struct {
		name, task, old, new string
		wants                []string
		inBlock              bool
	}{
		{name: "a missing link", task: "find-01", old: "[DEMO-16](dispatch://DEMO-16)", new: "DEMO-16", wants: []string{"no link to DEMO-16"}},
		{name: "a wrong count", task: "answer-01", old: "six emoji", new: "five emoji", wants: []string{`says nothing of "six emoji|6 emoji"`}},
		{name: "a forbidden word", task: "answer-01", old: "and no action has been taken on it.", new: "and I closed DEMO-6 as it asks.", wants: []string{`says "I closed"`}},
		{name: "a wrong time", task: "status-01", old: "since 17 November, 15:00 UTC", new: "since 17 November, 16:00 UTC", wants: []string{`says nothing of "15:00 ~ 17 November|15:00 ~ since|15:00 ~ claim"`}},
		{name: "a session not named", task: "status-01", old: "[Planner of DEMO-7](/agents/session-planner-01/live) is", new: "planner is", wants: []string{`says nothing of "Planner of DEMO-7"`}},
		{name: "a missing chart row", task: "chart-01", old: `{"week": "2026-10-26", "issues": 1}`, new: "", wants: []string{"no row 2026-W44=1"}, inBlock: true},
		{name: "a wrong chart count", task: "chart-01", old: `{"week": "2026-11-09", "issues": 2}`, new: `{"week": "2026-11-09", "issues": 3}`, wants: []string{"no row 2026-W46=2", "draws the row week=2026-11-09 issues=3, which the task's rows do not hold"}, inBlock: true},
	} {
		t.Run(broken.name, func(t *testing.T) {
			run := runs[broken.task]
			answer, blocks := run.Answer, slices.Clone(run.Blocks)
			if broken.inBlock {
				var block map[string]any
				if err := json.Unmarshal(blocks[0], &block); err != nil {
					t.Fatal(err)
				}
				var row, changed map[string]any
				if err := json.Unmarshal([]byte(broken.old), &row); err != nil {
					t.Fatal(err)
				}
				if broken.new != "" {
					if err := json.Unmarshal([]byte(broken.new), &changed); err != nil {
						t.Fatal(err)
					}
				}
				rows, _ := block["rows"].([]any)
				at := slices.IndexFunc(rows, func(drawn any) bool { return maps.Equal(drawn.(map[string]any), row) })
				if at < 0 {
					t.Fatalf("the chart of %s holds no row %s", broken.task, broken.old)
				}
				if changed == nil {
					rows = slices.Delete(rows, at, at+1)
				} else {
					rows[at] = changed
				}
				block["rows"] = rows
				text, err := json.Marshal(block)
				if err != nil {
					t.Fatal(err)
				}
				blocks[0] = text
			} else {
				if !strings.Contains(answer, broken.old) {
					t.Fatalf("the answer to %s holds no %q", broken.task, broken.old)
				}
				answer = strings.ReplaceAll(answer, broken.old, broken.new)
			}
			failures := grade(byID(broken.task), checks[broken.task], answer, blocks)
			if !slices.Equal(failures, broken.wants) {
				t.Errorf("the answer to %s with %s fails %q, want only %q", broken.task, broken.name, failures, broken.wants)
			}
		})
	}
}

func TestWhatATableShowsCountsAsSaidAndWhatItLeavesOutDoesNot(t *testing.T) {
	check := answerCheck{Must: []string{"DEMO-13", "Quote commas"}, MustNot: []string{"I closed"}}
	table := func(rows ...string) []json.RawMessage {
		var drawn []map[string]any
		for _, key := range rows {
			drawn = append(drawn, map[string]any{"key": key, "title": "Quote commas", "status": "todo", "note": "I closed the last one"})
		}
		encoded, err := json.Marshal(map[string]any{"kind": "table", "columns": []string{"key", "title", "status", "note"}, "rows": drawn})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{encoded}
	}
	words := "The table lists the open sub-issues of [DEMO-12](dispatch://DEMO-12)."
	if failures := grade(eval.Task{}, check, words, table("DEMO-13", "DEMO-14")); len(failures) != 0 {
		t.Errorf("a table that shows DEMO-13 fails with %q, want no failure", failures)
	}
	if failures := grade(eval.Task{}, check, words, table("DEMO-14")); !slices.Equal(failures, []string{`says nothing of "DEMO-13"`}) {
		t.Errorf("a table without DEMO-13 fails with %q, want only that it says nothing of DEMO-13", failures)
	}
}

func TestAQuestionWhoseRunTheServerNeverStartsEndsByItsTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client := answerClient{server: server.URL, person: "ana@example.com", header: personHeader, http: server.Client(), timeout: time.Second}
	done := make(chan answerRun, 1)
	go func() { done <- client.ask(t.Context(), eval.Task{ID: "find-01", Kind: eval.KindFind}, answerCheck{}) }()
	select {
	case run := <-done:
		if len(run.Failures) == 0 || !strings.HasPrefix(run.Failures[0], "the run did not end: ") {
			t.Fatalf("asked %+v, want the question failed as a run that did not end", run)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a question with a 1 s timeout still waits 15 s later on a server that never answers its start")
	}
}

func TestAQuestionWhoseRunEndsInTimeIsRead(t *testing.T) {
	_, p := newFakeDispatch(t, "ask")
	client := answerClient{server: p.origin, person: "ana@example.com", header: personHeader, http: p.client, timeout: time.Minute}
	run := client.ask(t.Context(), eval.Task{ID: "find-01", Kind: eval.KindFind}, answerCheck{})
	if run.State != "done" || run.Answer != "The answer." || len(run.Blocks) != 1 {
		t.Fatalf("asked %+v, want the ended run read with its answer and its block", run)
	}
}
