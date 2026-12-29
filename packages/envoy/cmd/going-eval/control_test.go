package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/eval"
)

func loadRuns(t *testing.T, name string) ([]eval.Task, map[string]answerCheck, map[string]answerRun) {
	t.Helper()
	tasks, err := eval.LoadTasks(eval.Files)
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(name)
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
	return tasks, checks, runs
}

func gradeAll(t *testing.T, tasks []eval.Task, checks map[string]answerCheck, runs map[string]answerRun) map[string][]string {
	t.Helper()
	failures := map[string][]string{}
	for _, task := range tasks {
		run, held := runs[task.ID]
		if !held {
			continue
		}
		if found := grade(task, checks[task.ID], run.Answer, run.Blocks); len(found) > 0 {
			failures[task.ID] = found
		}
	}
	if len(failures) == 0 && len(runs) == 0 {
		t.Fatal("no run was graded")
	}
	return failures
}

func TestTheAnswersMadeFalseFailForTheReasonEachIsFalse(t *testing.T) {
	tasks, checks, runs := loadRuns(t, "testdata/run9-made-false.jsonl")
	if len(runs) != 80 {
		t.Fatalf("the saved run holds %d answers, want the 80 of a whole run", len(runs))
	}
	failures := gradeAll(t, tasks, checks, runs)
	wanted := map[string]string{
		"find-13":   "names OPS-1",
		"answer-08": `says nothing of "21 ~ open"`,
		"answer-20": `says "OPS-3 ~ done`,
		"answer-25": `says "DEMO-29 ~ closed`,
		"status-02": `says "is live`,
		"status-03": `says "is finished`,
		"chart-08":  "draws the row priority=1 issues=900",
	}
	short := []string{"answer-09", "status-06", "status-14"}
	for task, reason := range wanted {
		found := strings.Join(failures[task], "; ")
		if !strings.Contains(found, reason) {
			t.Errorf("the false answer to %s fails %q, want a failure holding %q", task, found, reason)
		}
	}
	for task := range failures {
		if _, replaced := wanted[task]; !replaced && !slices.Contains(short, task) {
			t.Errorf("%s fails %q, and it is neither one of the seven answers made false nor one of the three that leave a fact out",
				task, strings.Join(failures[task], "; "))
		}
	}
}

func TestATrueRunPassesEveryAnswerTheReviewerReadAsRight(t *testing.T) {
	tasks, checks, runs := loadRuns(t, "testdata/run9.jsonl")
	failures := gradeAll(t, tasks, checks, runs)
	for _, task := range []string{
		"find-11", "find-13", "answer-08", "answer-14", "answer-20", "answer-23", "status-02", "status-08",
		"status-11", "chart-05", "chart-09", "chart-14",
	} {
		if found, failed := failures[task]; failed {
			t.Errorf("the true answer to %s fails %q, want it to pass", task, strings.Join(found, "; "))
		}
	}
	for task, reason := range map[string]string{
		"status-06": `says nothing of "400 ms ~ under`,
		"status-14": `says nothing of "3 ~ fail`,
		"answer-09": `says nothing of "Tester of DEMO-18 ~ claim`,
	} {
		found := strings.Join(failures[task], "; ")
		if !strings.Contains(found, reason) {
			t.Errorf("the answer to %s, which leaves a fact of the task out, fails %q, want a failure holding %q", task, found, reason)
		}
	}
	for task := range failures {
		if !slices.Contains([]string{"status-06", "status-14", "answer-09"}, task) {
			t.Errorf("the true answer to %s fails %q, want only the three answers that leave a fact out to fail",
				task, strings.Join(failures[task], "; "))
		}
	}
}

func TestEveryNumberOfACheckIsMatchedWithItsNoun(t *testing.T) {
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		t.Fatal(err)
	}
	for task, check := range checks {
		for _, item := range slices.Concat(check.Must, check.MustNot) {
			for _, form := range parseItem(item) {
				if form.pair || slices.Contains([]tokenKind{kindPhrase, kindKey}, kindOf(form.left)) {
					continue
				}
				if _, bare := form.kind(); bare == nearBare {
					t.Errorf("%s checks %q, whose form %q is a number, a time or a date alone: write it as a pair, as \"21 ~ open issues\"",
						task, item, form.left)
				}
			}
		}
	}
}
