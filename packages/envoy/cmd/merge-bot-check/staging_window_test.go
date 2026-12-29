package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	windowS0  = "019b3f00-0000-7000-8000-000000000000"
	windowS1  = "019b3f00-0000-7000-8000-000000000001"
	windowS2  = "019b3f00-0000-7000-8000-000000000002"
	windowS3  = "019b3f00-0000-7000-8000-000000000003"
	windowSHA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	otherSHA  = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
)

func windowRunOf(t *testing.T, w *stagingWindowRecord, id int64) *windowRun {
	t.Helper()
	for i := range w.Pushes {
		for j := range w.Pushes[i].Runs {
			if w.Pushes[i].Runs[j].Run.ID == id {
				return &w.Pushes[i].Runs[j]
			}
		}
	}
	t.Fatalf("the window fixture has no run %d", id)
	return nil
}

func windowStagingOf(t *testing.T, w *stagingWindowRecord, id string) *stagingRead {
	t.Helper()
	for i := range w.Journal {
		if w.Journal[i].ID == id {
			return &w.Journal[i]
		}
	}
	t.Fatalf("the window fixture has no staging %s", id)
	return nil
}

func setSteps(r *windowRun, jobConclusion string, steps map[string]string) {
	r.Jobs[0].Conclusion = jobConclusion
	for i, step := range r.Jobs[0].Steps {
		if conclusion, ok := steps[step.Name]; ok {
			r.Jobs[0].Steps[i].Conclusion = new(conclusion)
			if conclusion == "" {
				r.Jobs[0].Steps[i].Status, r.Jobs[0].Steps[i].Conclusion = "in_progress", nil
			}
		}
	}
}

// reportFailed is the step list of a job beside the single job that failed in its own step, not a
// job that lost its runner.
var reportFailed = []runStep{{Name: "Send the test report", Status: "completed", Conclusion: new("failure")}}

// timeLimited gives j a run time of minutes and the check-run annotation GitHub writes when a job
// exceeds a limit of limit minutes.
func timeLimited(j *job, minutes, limit int) {
	started := time.Date(2026, 12, 20, 2, 10, 0, 0, time.UTC)
	j.StartedAt, j.CompletedAt = &started, new(started.Add(time.Duration(minutes)*time.Minute))
	j.Annotations = new([]string{fmt.Sprintf("The job running on runner GitHub Actions 7 has exceeded the maximum execution time of %d minutes.", limit)})
}

func runStagingWindow(t *testing.T, w stagingWindowRecord) (int, string) {
	t.Helper()
	b, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "window.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestStagingWindowFromFile(t *testing.T) {
	t.Parallel()
	ref := func(staging string, n int) string { return fmt.Sprintf("automation/merge-bot/%s/%d", staging, n) }
	person := &runActor{Login: "octocat", ID: 583231}
	for _, tc := range []struct {
		name  string
		edit  func(*testing.T, *stagingWindowRecord)
		code  int
		fault string
	}{
		{"window-pass", nil, 0, "3 pushes under automation/merge-bot/ in 2 stagings, 3 runs of .github/workflows/ci.yaml; verdicts: passed 1, splits 1"},
		{"red-group-lands", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "lands" }, 0, "lands 1"},
		{"red-group-leaves", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "leaves" }, 0, "leaves 1"},
		{"red-group-unknown", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "unknown" }, 0, "unknown 1"},
		{"cause-verdict-not-ready", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "not_ready" }, 0, "not_ready 1"},
		{"lost-run-job-cancelled", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "cancelled", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": "cancelled"})
		}, 0, "PASS: staging"},
		{"lost-run-runner-lost", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": ""})
		}, 0, "PASS: staging"},
		{"lost-run-job-cancelled-beside-a-passed-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9002)
			setSteps(r, "cancelled", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": "cancelled"})
			r.Jobs, r.JobsTotal = append(r.Jobs, job{ID: 79201, Name: "report", Status: "completed", Conclusion: "success", Steps: []runStep{}}), new(2)
		}, 0, "PASS: staging"},

		{"no-push", func(_ *testing.T, w *stagingWindowRecord) {
			w.Pushes, w.Journal = []windowPush{}, w.Journal[:1]
		}, 1, "GitHub's repository activity lists no push under refs/heads/automation/merge-bot/ from 2026-12-20T00:00:00Z to 2026-12-20T12:00:00Z"},
		{"push-without-ci-run", func(_ *testing.T, w *stagingWindowRecord) {
			w.Pushes[2].Runs, w.Pushes[2].RunsTotal = []windowRun{}, new(0)
		}, 1,
			"push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z started no run of .github/workflows/ci.yaml"},
		{"run-at-other-commit", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Run.HeadSHA, r.BazelBEP.Identity.HeadSHA = otherSHA, otherSHA
		}, 1, "run 9001 tests " + otherSHA + ", not staging " + windowS1 + "'s commit " + windowSHA},
		{"run-event-not-push", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Run.Event = "workflow_dispatch" }, 1,
			`run 9001 event is "workflow_dispatch", not push`},
		{"run-actor-not-bot", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Run.Actor = person }, 1,
			"run 9001 actor is octocat (583231), not legion-implementer[bot] (343353655)"},
		{"run-triggering-actor-not-the-bot-is-not-judged", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Run.TriggeringActor = person }, 0, "PASS: staging"},
		{"run-of-other-workflow", func(t *testing.T, w *stagingWindowRecord) {
			other := *windowRunOf(t, w, 9001)
			other.Run.ID, other.Run.Path, other.BazelBEP = 9101, ".github/workflows/other.yaml", nil
			w.Pushes[2].Runs, w.Pushes[2].RunsTotal = append(w.Pushes[2].Runs, other), new(2)
		}, 1, "push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z started run 9101 of .github/workflows/other.yaml, not .github/workflows/ci.yaml"},
		{"evidence-without-bazel-bep", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).BazelBEP = nil }, 1,
			"run 9001 is the run staging " + windowS1 + " ended on with verdict passed, and it has no bazel-bep artifact of that run and commit"},
		{"evidence-bazel-bep-of-other-run", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).BazelBEP.Identity.RunID = 9002 }, 1,
			"run 9001 is the run staging " + windowS1 + " ended on with verdict passed, and it has no bazel-bep artifact of that run and commit"},
		{"red-evidence-without-bazel-bep", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9003).BazelBEP = nil }, 1,
			"run 9003 is the run staging " + windowS2 + " ended on with verdict splits, and it has no bazel-bep artifact of that run and commit"},
		{"lost-run-build-and-test-failed-without-artifact", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": "failure"})
		}, 1, `run 9002's "Build and test" step concluded failure, and the run has no bazel-bep artifact of that run and commit (the journal records it lost)`},
		{"lost-run-build-and-test-succeeded-without-artifact", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "success", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": "success"})
		}, 1, `run 9002's "Build and test" step concluded success, and the run has no bazel-bep artifact of that run and commit (the journal records it lost)`},
		{"lost-run-without-cause-in-job-record", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Run actions/upload-artifact": "failure"})
		}, 1, `the journal records run 9002 lost and it has no bazel-bep artifact, but its attempt-1 record of job ci shows no failed step before "Build and test", no cancellation and no lost runner`},
		{"lost-run-with-only-a-cancelled-job-beside-ci", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9002)
			setSteps(r, "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Run actions/upload-artifact": "failure"})
			r.Jobs, r.JobsTotal = append(r.Jobs, job{ID: 79201, Name: "report", Status: "completed", Conclusion: "cancelled", Steps: []runStep{}}), new(2)
		}, 1, `the journal records run 9002 lost and it has no bazel-bep artifact, but its attempt-1 record of job ci shows no failed step before "Build and test", no cancellation and no lost runner`},
		{"ended-run-without-journal-verdict", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = slices.DeleteFunc(w.Journal, func(s stagingRead) bool { return s.ID == windowS1 })
		}, 1, "run 9001 ended, and the bot's journal holds no staging that pushed " + ref(windowS1, 1)},
		{"staging-in-flight-at-window-end", func(t *testing.T, w *stagingWindowRecord) {
			s := windowStagingOf(t, w, windowS2)
			s.Verdict, s.EndedAt = "", nil
		}, 1, "staging " + windowS2 + " has not settled: its journal verdict is empty or it records no end"},
		{"restart-after-window-end", func(t *testing.T, w *stagingWindowRecord) {
			s := windowStagingOf(t, w, windowS2)
			ended := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
			s.EndedAt = &ended
			s.Pushes = append(s.Pushes, stagingPushRead{N: 3, Ref: ref(windowS2, 3), Reason: "outside_cancel", Run: 9004,
				IntendedAt: time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC), SentAt: new(time.Date(2026, 12, 20, 12, 30, 5, 0, time.UTC))})
		}, 1, "staging " + windowS2 + " has not settled by the window's end: it pushed " + ref(windowS2, 3) + " at 2026-12-20T12:30:05Z, after 2026-12-20T12:00:00Z"},
		{"run-lists-job-other-than-ci", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Jobs[0].Name = "ci-ok" }, 1,
			"run 9001 lists the jobs [ci-ok], not one job named ci"},
		{"run-lists-a-job-named-neither-ci-nor-report", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "main-cache", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(2)
		}, 1, "run 9001 lists the jobs [main-cache] beside ci; a staging run lists ci, and may list report, and no other job"},
		{"run-lists-ci-report-and-a-third-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs,
				job{ID: 79101, Name: "report", Status: "completed", Conclusion: "success"},
				job{ID: 79102, Name: "publish", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(3)
		}, 1, "run 9001 lists the jobs [publish] beside ci; a staging run lists ci, and may list report, and no other job"},
		{"run-lists-two-jobs-named-report", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs,
				job{ID: 79101, Name: "report", Status: "completed", Conclusion: "success"},
				job{ID: 79102, Name: "report", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(3)
		}, 1, "run 9001 lists the jobs [report] beside ci; a staging run lists ci, and may list report, and no other job"},
		{"verdict-from-ci-not-from-report", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "failure", "failure"
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "report", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(2)
		}, 1, "but run 9001's ci job concluded failure, not success"},
		{"run-lists-ci-beside-a-skipped-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append([]job{{ID: 79101, Name: "report", Status: "completed", Conclusion: "skipped"}}, r.Jobs...)
			r.JobsTotal = new(2)
		}, 0, "PASS: staging"},
		{"run-lists-ci-twice", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, r.Jobs[0])
			r.JobsTotal = new(2)
		}, 1, "run 9001 lists the jobs [ci ci], not one job named ci"},
		{"run-lists-the-verdict-job-beside-ci", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "ci-ok", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(2)
		}, 1, "run 9001 lists the jobs [ci ci-ok], and the verdict job ci-ok makes it a run of the split workflow, not of the one job ci"},
		{"passed-run-with-a-failed-job-beside-ci", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal, r.Run.Conclusion = new(2), "failure"
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's report job concluded failure, which makes the run red"},
		{"split-run-with-ci-failed-beside-a-passed-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(2)
		}, 0, "splits 1"},
		{"split-run-with-ci-passed-beside-a-failed-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure", Steps: reportFailed})
			r.JobsTotal = new(2)
		}, 1, "but run 9003 failed in its report job report alone, which lands the staging on ci's own result"},
		// Where ci did not pass, the bot has no verdict to land on: the report job's failure
		// decides nothing and the recorded verdict stands.
		{"split-run-with-ci-skipped-beside-a-failed-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "skipped", "failure"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
		}, 0, "splits 1"},
		// A cancelled publisher ends the run too, and asks for no new push. Without the report
		// job's exception the cancellation makes the verdict unread, so this row fails there.
		{"lands-run-with-ci-skipped-beside-a-failed-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "skipped", "failure"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
			windowStagingOf(t, w, windowS2).Verdict = "lands"
		}, 1, "but run 9003's ci job concluded skipped, so the run gave no verdict to land on"},
		{"split-run-with-ci-passed-beside-a-cancelled-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "cancelled", Annotations: &[]string{}})
			r.JobsTotal = new(2)
		}, 1, "but run 9003 failed in its report job report alone, which lands the staging on ci's own result"},
		{"lands-run-with-ci-passed-beside-a-cancelled-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "cancelled"})
			r.JobsTotal = new(2)
			windowStagingOf(t, w, windowS2).Verdict = "lands"
		}, 0, "lands 1"},
		// A name two jobs carry names no publisher, and the job-set rule refuses such a run first.
		{"lands-run-with-ci-passed-beside-two-failed-report-jobs", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs,
				job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"},
				job{ID: 79302, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(3)
			windowStagingOf(t, w, windowS2).Verdict = "lands"
		}, 1, "the journal records staging " + windowS2 + "'s verdict lands, but run 9003's job report lost its runner, and the bot restarts such a run"},
		{"lands-run-with-ci-passed-beside-a-failed-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
			windowStagingOf(t, w, windowS2).Verdict = "lands"
		}, 0, "lands 1"},
		{"split-run-with-ci-passed-beside-a-failed-report-job-in-a-passed-run", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure", Steps: reportFailed})
			r.JobsTotal, r.Run.Conclusion = new(2), "success"
		}, 1, "but run 9003 failed in its report job report alone, which lands the staging on ci's own result"},
		{"split-run-with-the-exempt-job-beside-a-passed-ci", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "private-names", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
		}, 1, "run 9003 lists the jobs [private-names] beside ci; a staging run lists ci, and may list report, and no other job"},
		{"split-run-with-ci-passed-beside-a-passed-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "success"})
			r.JobsTotal, r.Run.Conclusion = new(2), "success"
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but run 9003's ci job concluded success, not a failure"},
		{"passed-run-with-the-exempt-job-beside-ci", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "private-names", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
		}, 1, "run 9001 lists the jobs [private-names] beside ci; a staging run lists ci, and may list report, and no other job"},
		{"split-run-after-ci-was-cancelled", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "cancelled", "cancelled"
		}, 3, "the journal records staging " + windowS2 + "'s verdict splits, and it depends on whether run 9003's cancelled job ci reached its time limit; the record holds no check-run annotations of that job to show it"},
		{"split-run-with-ci-cancelled-beside-a-failed-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "cancelled"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
		}, 3, "run 9003's cancelled job ci reached its time limit; the record holds no check-run annotations"},
		// The report job's time limit no longer reddens the run, so ci's own cancellation decides,
		// and without its check-run annotations the verdict is unread.
		{"split-run-with-ci-cancelled-beside-a-timed-out-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "cancelled"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "timed_out"})
			r.JobsTotal = new(2)
		}, 3, "run 9003's cancelled job ci reached its time limit; the record holds no check-run annotations"},
		{"split-run-after-ci-reached-its-time-limit", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "cancelled", "cancelled"
			timeLimited(&r.Jobs[0], 100, 100)
		}, 0, "splits 1"},
		{"split-run-after-ci-was-cancelled-before-its-time-limit", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "cancelled", "cancelled"
			timeLimited(&r.Jobs[0], 30, 100)
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but run 9003's job ci was cancelled before its time limit, and the bot restarts such a run"},
		{"split-run-after-ci-was-cancelled-with-no-annotation", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "cancelled", "cancelled"
			r.Jobs[0].Annotations = new([]string{})
		}, 1, "run 9003's job ci was cancelled before its time limit, and the bot restarts such a run"},
		{"split-run-with-ci-failed-in-its-work-step-beside-a-cancelled-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "cancelled", Annotations: new([]string{})})
			r.JobsTotal = new(2)
		}, 0, "splits 1"},
		{"split-run-with-ci-failed-in-setup-beside-a-cancelled-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			setSteps(r, "failure", map[string]string{"Run actions/checkout": "failure", "Build and test": "skipped"})
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "cancelled", Annotations: new([]string{})})
			r.JobsTotal = new(2)
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but run 9003's ci job failed before its work step, and the bot runs the group again"},
		// Whichever job reached its time limit, the bot's cause is unknown and the staging splits,
		// and the publisher's own time limit stops no restart (mergebot.StagingConfig.recoveryOf).
		{"split-run-with-ci-skipped-beside-a-timed-out-report-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "skipped", "cancelled"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "timed_out"})
			r.JobsTotal = new(2)
		}, 0, "splits 1"},
		{"lands-run-with-ci-failed-in-its-work-step-beside-a-timed-out-report-job", func(t *testing.T, w *stagingWindowRecord) {
			windowStagingOf(t, w, windowS2).Verdict = "lands"
			r := windowRunOf(t, w, 9003)
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "timed_out"})
			r.JobsTotal = new(2)
		}, 1, "the journal records staging " + windowS2 + "'s verdict lands, but run 9003's job report reached its time limit, which makes the bot's cause unknown"},
		// A job that failed after its work step ran failed its test work, not its setup, and the
		// bot runs the group again for neither.
		{"split-run-with-ci-failed-after-its-work-step", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			setSteps(r, "failure", map[string]string{"Build and test": "success", "Run actions/upload-artifact": "failure"})
		}, 0, "splits 1"},
		{"split-run-with-ci-passed-beside-a-job-that-lost-its-runner", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion = "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure"})
			r.JobsTotal = new(2)
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but run 9003 failed in its report job report alone, which lands the staging on ci's own result"},
		{"split-run-with-ci-skipped-beside-a-failed-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "skipped", "success"
			r.Jobs = append(r.Jobs, job{ID: 79301, Name: "report", Status: "completed", Conclusion: "failure", Steps: reportFailed})
			r.JobsTotal = new(2)
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but run 9003's ci job concluded skipped, not a failure"},
		{"failed-run-recorded-as-passed", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "passed" }, 1,
			"the journal records staging " + windowS2 + "'s verdict passed, but run 9003's ci job concluded failure, not success"},
		{"passed-run-recorded-as-splits", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS1).Verdict = "splits" }, 1,
			"the journal records staging " + windowS1 + "'s verdict splits, but run 9001's ci job concluded success, not a failure"},
		{"bazel-bep-without-shared-cache", func(t *testing.T, w *stagingWindowRecord) {
			delete(windowRunOf(t, w, 9001).BazelBEP.Invocations[1].Options, "remote_cache")
		}, 1, "artifact bazel-bep of run 9001 invocation invocation-9001 has no remote cache"},
		{"bazel-bep-without-native-writes", func(t *testing.T, w *stagingWindowRecord) {
			windowRunOf(t, w, 9003).BazelBEP.Invocations[1].Options["remote_upload_local_results"] = "false"
		}, 1, "artifact bazel-bep of run 9003 invocation invocation-9003 has no native writes"},

		{"settled-after-the-window-end", func(t *testing.T, w *stagingWindowRecord) {
			windowStagingOf(t, w, windowS2).EndedAt = new(time.Date(2026, 12, 20, 12, 1, 0, 0, time.UTC))
		}, 1, "staging " + windowS2 + " settled at 2026-12-20T12:01:00Z, after the window's end 2026-12-20T12:00:00Z"},
		{"started-in-the-window-with-its-first-push-pending", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = append(w.Journal, stagingRead{ID: windowS3, SHA: windowSHA, StartedAt: time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC), Pushes: []stagingPushRead{}})
		}, 1, "staging " + windowS3 + " has not settled: its journal verdict is empty or it records no end"},
		{"started-in-the-window-and-ended-before-any-push", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = append(w.Journal, stagingRead{ID: windowS3, SHA: windowSHA, StartedAt: time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC),
				EndedAt: new(time.Date(2026, 12, 20, 11, 1, 0, 0, time.UTC)), Verdict: "conflict", Pushes: []stagingPushRead{}})
		}, 0, "conflict 1"},
		{"a-partial-job-list", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).JobsTotal = new(2) }, 3,
			"run 9001's attempt-1 jobs list 1 of their total_count 2"},
		{"a-job-list-with-no-total", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).JobsTotal = nil }, 3,
			"run 9001's attempt-1 jobs record no total_count"},
		{"a-run-with-no-status", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Run.Status = "" }, 3,
			`run 9001 is "" at the read, not completed`},
		{"an-unfinished-run-with-no-journal-staging", func(t *testing.T, w *stagingWindowRecord) {
			w.Journal = slices.DeleteFunc(w.Journal, func(s stagingRead) bool { return s.ID == windowS1 })
			r := windowRunOf(t, w, 9001)
			r.Run.Status, r.Run.Conclusion = "in_progress", ""
		}, 3, `run 9001 is "in_progress" at the read, not completed, so it gives no result yet`},
		{"a-lost-run-with-no-steps", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9002).Jobs[0].Steps = nil }, 3,
			"run 9002 has no bazel-bep artifact, and its attempt-1 job record holds no steps"},
		{"a-job-with-no-status", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Jobs[0].Status = "" }, 3,
			"run 9001's job ci records no status"},
		{"a-later-attempt", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Run.Attempt = 2 }, 3,
			"run 9001's latest attempt is 2"},
		{"the-journal-names-another-final-run", func(t *testing.T, w *stagingWindowRecord) {
			windowStagingOf(t, w, windowS2).Pushes[1].Run = 9002
		}, 1, "the bot's journal names run 9002 for the push of " + ref(windowS2, 2) + ", but GitHub's run of .github/workflows/ci.yaml at that push is run 9003"},
		{"the-journal-names-no-final-run", func(t *testing.T, w *stagingWindowRecord) {
			windowStagingOf(t, w, windowS2).Pushes[1].Run = 0
		}, 1, "the bot's journal names no run for the push of " + ref(windowS2, 2) + ", which staging " + windowS2 + " ended on with verdict splits"},
		{"the-activity-push-names-another-commit", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes[2].After = otherSHA }, 1,
			"the push of " + ref(windowS1, 1) + " moved it to " + otherSHA + ", not staging " + windowS1 + "'s commit " + windowSHA},
		{"two-ci-runs-at-one-push", func(t *testing.T, w *stagingWindowRecord) {
			second := *windowRunOf(t, w, 9001)
			second.Run.ID, second.BazelBEP = 9005, nil
			w.Pushes[2].Runs, w.Pushes[2].RunsTotal = append(w.Pushes[2].Runs, second), new(2)
		}, 1, "push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z started 2 runs of .github/workflows/ci.yaml, not one"},
		{"a-recorded-push-before-the-window", func(_ *testing.T, w *stagingWindowRecord) {
			w.Pushes[2].Timestamp = time.Date(2026, 12, 19, 23, 59, 0, 0, time.UTC)
		}, 1, "the record holds a push of refs/heads/" + ref(windowS1, 1) + " at 2026-12-19T23:59:00Z, outside its window"},
		{"a-ref-prefix-that-matches-no-recorded-push", func(_ *testing.T, w *stagingWindowRecord) { w.RefPrefix = "automation/other/" }, 1,
			"the record holds a push of refs/heads/" + ref(windowS2, 2) + " at 2026-12-20T02:10:05Z, outside its window of pushes under refs/heads/automation/other/"},
		{"a-ref-prefix-without-its-slash", func(_ *testing.T, w *stagingWindowRecord) { w.RefPrefix = "automation/merge-bot" }, 1,
			`the ref prefix "automation/merge-bot" does not end in /`},
		{"a-build-invocation-without-shared-cache", func(t *testing.T, w *stagingWindowRecord) {
			delete(windowRunOf(t, w, 9003).BazelBEP.Invocations[0].Options, "remote_cache")
		}, 1, "artifact bazel-bep of run 9003 invocation invocation-9003-build has no remote cache"},

		{"a-partial-run-list", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes[2].RunsTotal = new(2) }, 3,
			"the runs at the push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z list 1 of their total_count 2"},
		{"a-run-list-with-no-total", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes[2].RunsTotal = nil }, 3,
			"the runs at the push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z record no total_count"},
		{"started-before-the-window-with-its-first-push-pending-in-it", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = append(w.Journal, stagingRead{ID: windowS3, SHA: windowSHA, StartedAt: time.Date(2026, 12, 19, 23, 59, 0, 0, time.UTC),
				Pushes: []stagingPushRead{{N: 1, Ref: ref(windowS3, 1), Reason: "first", IntendedAt: time.Date(2026, 12, 20, 0, 1, 0, 0, time.UTC)}}})
		}, 1, "staging " + windowS3 + " has not settled: its journal verdict is empty or it records no end"},
		{"a-journal-row-with-no-pushes", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = append(w.Journal, stagingRead{ID: windowS3, SHA: windowSHA, StartedAt: time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC),
				EndedAt: new(time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC)), Verdict: "passed"})
		}, 3, "the bot's journal row of staging " + windowS3 + " holds no list of pushes"},
		{"an-artifact-with-no-build-invocation", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.BazelBEP.Invocations = r.BazelBEP.Invocations[1:]
		}, 3, "the bazel-bep artifact of run 9001 holds no build invocation"},
		{"a-passed-journal-row-with-an-empty-push-list", func(_ *testing.T, w *stagingWindowRecord) {
			w.Journal = append(w.Journal, stagingRead{ID: windowS3, SHA: windowSHA, StartedAt: time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC),
				EndedAt: new(time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC)), Verdict: "passed", Pushes: []stagingPushRead{}})
		}, 3, "the bot's journal row of staging " + windowS3 + " has verdict passed, which a run gives, and records no push"},
		{"a-passing-run-with-only-a-build-invocation", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.BazelBEP.Invocations = r.BazelBEP.Invocations[:1]
		}, 3, `run 9001's "Build and test" step succeeded, and its bazel-bep artifact holds no test invocation`},
		{"a-renamed-work-step-without-a-test-invocation", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.BazelBEP.Invocations = r.BazelBEP.Invocations[:1]
			for i := range r.Jobs[0].Steps {
				if r.Jobs[0].Steps[i].Name == "Build and test" {
					r.Jobs[0].Steps[i].Name = "Build the group"
				}
			}
		}, 3, `run 9001's attempt-1 job "ci" does not record the configured "Build and test" step`},
		{"a-red-run-with-only-a-build-invocation", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			r.BazelBEP.Invocations = r.BazelBEP.Invocations[:1]
		}, 0, "PASS: staging"},
		{"activity-unread", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes = nil }, 3, "GitHub's repository activity was not read"},
		{"activity-not-read-past-since", func(_ *testing.T, w *stagingWindowRecord) {
			w.ActivityReadTo = new(time.Date(2026, 12, 20, 0, 10, 0, 0, time.UTC))
		}, 3, "GitHub's repository activity was read back to 2026-12-20T00:10:00Z only, not past the window's start 2026-12-20T00:00:00Z"},
		{"activity-misses-a-journal-push", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes = w.Pushes[1:] }, 3,
			"the bot's journal records push " + ref(windowS2, 2) + " sent at 2026-12-20T02:10:05Z, which GitHub's repository activity as read does not list, so that read is incomplete"},
		{"runs-unread", func(_ *testing.T, w *stagingWindowRecord) { w.Pushes[2].Runs = nil }, 3,
			"the runs at the push of " + ref(windowS1, 1) + " at 2026-12-20T01:01:05Z were not read"},
		{"jobs-unread", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Jobs = nil }, 3, "run 9001 enumerated no attempt-1 jobs"},
		{"journal-unread", func(_ *testing.T, w *stagingWindowRecord) { w.Journal = nil }, 3, "the bot's staging journal was not read"},
		{"verdict-unknown-to-check", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "merged" }, 3,
			`staging ` + windowS2 + ` has verdict "merged", which this check does not know`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := readFixture[stagingWindowRecord](t, "staging", "window-pass")
			if tc.edit != nil {
				tc.edit(t, &w)
			}
			code, text := runStagingWindow(t, w)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			if findings := strings.Count(text, "FAIL: ") + strings.Count(text, "UNKNOWN: "); tc.code != 0 && findings != 1 && !slices.Contains(severalFindings, tc.name) {
				t.Errorf("%s gives %d findings, want its one fault alone: %s", tc.name, findings, text)
			}
		})
	}
}

var severalFindings = []string{"restart-after-window-end", "two-ci-runs-at-one-push", "a-ref-prefix-that-matches-no-recorded-push",
	"lands-run-with-ci-passed-beside-two-failed-report-jobs"}

func TestStagingWindowArguments(t *testing.T) {
	t.Parallel()
	window := []string{"staging", "--build-step", "Build and test", "--ref-prefix", "automation/merge-bot/", "--github-api", "http://127.0.0.1:1"}
	for _, tc := range []struct {
		name  string
		args  []string
		fault string
	}{
		{"run", []string{"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--run", "101"}, "--ref-prefix reads a window and refuses --run and --sha"},
		{"sha", []string{"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--sha", windowSHA}, "--ref-prefix reads a window and refuses --run and --sha"},
		{"since-after-until", []string{"--since", "2026-12-20T12:00:00Z", "--until", "2026-12-20T00:00:00Z"}, "--ref-prefix needs --since before --until, each RFC 3339"},
		{"since-equals-until", []string{"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T00:00:00Z"}, "--ref-prefix needs --since before --until, each RFC 3339"},
		{"until-missing", []string{"--since", "2026-12-20T00:00:00Z"}, "--ref-prefix needs --since before --until, each RFC 3339"},
		{"since-not-rfc3339", []string{"--since", "2026-12-20", "--until", "2026-12-20T12:00:00Z"}, "--ref-prefix needs --since before --until, each RFC 3339"},
		{"prefix-without-its-slash", []string{"--ref-prefix", "automation/merge-bot", "--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z"}, "--ref-prefix must end in /"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(slices.Clone(window), tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.fault) {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 2 with %q", code, &stdout, &stderr, tc.fault)
			}
		})
	}
}

// The report job is the one job a staging run may list beside the single job. A settings file that
// gives it the name of the single job or the verdict job describes no run GitHub can produce, so
// the check refuses it rather than reading a run against it.
func TestStagingRefusesAReportJobThatNamesTheSingleJob(t *testing.T) {
	t.Parallel()
	config := writeAuditActions(t, `{"workflow":"verify-group.yml","singleJob":"ci","reportJob":"ci","buildStep":"Build and test"}`)
	var stdout, stderr bytes.Buffer
	args := []string{"staging", "--build-step", "Build and test", "--ref-prefix", "automation/merge-bot/", "--github-api", "http://127.0.0.1:1",
		"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--actions-config", config}
	code := run(t.Context(), args, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), `reportJob "ci" cannot name the single job or the verdict job`) {
		t.Fatalf("exit=%d stderr=%q, want exit 3 refusing a report job that names the single job", code, &stderr)
	}
}

// An exempt job must complete and leave the run green, so one name under both settings describes
// two readings of one job. The check refuses it rather than reading a run against it.
func TestStagingRefusesAReportJobThatNamesTheExemptJob(t *testing.T) {
	t.Parallel()
	config := writeAuditActions(t, `{"workflow":"verify-group.yml","singleJob":"ci","exemptJob":"report","reportJob":"report","buildStep":"Build and test"}`)
	var stdout, stderr bytes.Buffer
	args := []string{"staging", "--build-step", "Build and test", "--ref-prefix", "automation/merge-bot/", "--github-api", "http://127.0.0.1:1",
		"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--actions-config", config}
	code := run(t.Context(), args, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), `reportJob "report" cannot name the exempt job`) {
		t.Fatalf("exit=%d stderr=%q, want exit 3 refusing a report job that names the exempt job", code, &stderr)
	}
}

func windowBEPArchive(t *testing.T, w http.ResponseWriter, evidence stagingCache, buildOff bool) {
	t.Helper()
	z := zip.NewWriter(w)
	invocations := evidence.Invocations
	if len(invocations) > 1 {
		build := invocations[0]
		if buildOff {
			build.Options = maps.Clone(build.Options)
			delete(build.Options, "remote_cache")
		}
		writeWindowStream(t, z, "build.json", []cacheInvocation{build})
		invocations = invocations[1:]
	}
	writeWindowStream(t, z, "bep.json", invocations)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeWindowStream(t *testing.T, z *zip.Writer, name string, invocations []cacheInvocation) {
	t.Helper()
	f, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	bep := json.NewEncoder(f)
	for _, invocation := range invocations {
		var list []map[string]any
		for name, value := range invocation.Options {
			list = append(list, map[string]any{"optionName": name, "optionValue": value})
		}
		if err := bep.Encode(map[string]any{"started": map[string]any{"uuid": invocation.ID, "command": invocation.Command}}); err != nil {
			t.Fatal(err)
		}
		if err := bep.Encode(map[string]any{"structuredCommandLine": map[string]any{"commandLineLabel": "canonical", "sections": []any{map[string]any{"sectionLabel": "command options", "optionList": map[string]any{"option": list}}}}}); err != nil {
			t.Fatal(err)
		}
	}
}

type windowStandIn struct {
	mu         sync.Mutex
	days       []string
	runsReads  []string
	fail       string
	buildOff   bool
	hiddenRuns int
}

func (s *windowStandIn) handler(t *testing.T, fixture stagingWindowRecord) http.HandlerFunc {
	t.Helper()
	activity := func(ref, after, kind, at string) map[string]any {
		return map[string]any{"ref": ref, "after": after, "activity_type": kind, "timestamp": at, "actor": standInBot}
	}
	pushJSON := func(p windowPush) map[string]any {
		return activity(p.Ref, p.After, p.Type, p.Timestamp.Format(time.RFC3339))
	}
	runs := map[int64]windowRun{}
	annotations := map[string][]string{}
	for _, p := range fixture.Pushes {
		for _, r := range p.Runs {
			// The jobs list serves no annotations: the window reads them from each check run.
			r.Jobs = slices.Clone(r.Jobs)
			for i := range r.Jobs {
				if r.Jobs[i].Annotations != nil {
					_, check, _ := strings.Cut(r.Jobs[i].CheckRunURL, "/check-runs/")
					annotations["/repos/acme/widgets/check-runs/"+check+"/annotations"] = *r.Jobs[i].Annotations
				}
				r.Jobs[i].Annotations = nil
			}
			runs[r.Run.ID] = r
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		query := r.URL.Query()
		s.mu.Lock()
		fail := s.fail
		s.mu.Unlock()
		if fail != "" && strings.HasPrefix(r.URL.Path, fail) {
			http.Error(w, "not readable", map[bool]int{true: http.StatusServiceUnavailable, false: http.StatusForbidden}[strings.HasPrefix(fail, "/api/")])
			return
		}
		var id int64
		switch {
		case r.URL.Path == "/repos/acme/widgets/activity":
			if query.Get("ref") != "" || query.Get("after") != "" {
				t.Errorf("activity read as %s", r.URL.RawQuery)
			}
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/1/activity?per_page=100&after=two>; rel="next"`, r.Host))
			_ = json.NewEncoder(w).Encode([]any{
				activity("refs/heads/automation/merge-bot/019b3f00-0000-7000-8000-000000000009/1", otherSHA, "branch_creation", "2026-12-20T13:00:00Z"),
				activity("refs/heads/main", otherSHA, "push", "2026-12-20T03:00:00Z"),
				pushJSON(fixture.Pushes[0]),
				activity("refs/heads/automation/merge-bot-build/019b3f00-0000-7000-8000-000000000008/1", otherSHA, "branch_creation", "2026-12-20T02:05:00Z"),
				activity(fixture.Pushes[1].Ref, fixture.Pushes[1].After, "branch_deletion", "2026-12-20T02:09:00Z"),
			})
		case r.URL.Path == "/repositories/1/activity":
			if query.Get("after") != "two" {
				t.Errorf("activity read past the entry before the window's start: %s", r.URL)
				_ = json.NewEncoder(w).Encode([]any{})
				return
			}
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/1/activity?per_page=100&after=three>; rel="next"`, r.Host))
			_ = json.NewEncoder(w).Encode([]any{
				pushJSON(fixture.Pushes[1]),
				activity("refs/heads/main", otherSHA, "pr_merge", "2026-12-20T01:30:00Z"),
				pushJSON(fixture.Pushes[2]),
				activity("refs/heads/automation/merge-bot/"+windowS0+"/1", "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", "branch_creation", "2026-12-19T22:01:05Z"),
			})
		case r.URL.Path == "/repos/acme/widgets/actions/runs":
			s.mu.Lock()
			s.runsReads = append(s.runsReads, query.Get("branch")+"@"+query.Get("head_sha"))
			s.mu.Unlock()
			list := []workflowRun{}
			for _, p := range fixture.Pushes {
				if strings.TrimPrefix(p.Ref, "refs/heads/") == query.Get("branch") && p.After == query.Get("head_sha") {
					for _, run := range p.Runs {
						list = append(list, run.Run)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list) + s.hiddenRuns, "workflow_runs": list})
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/runs/%d/attempts/1/jobs", &id):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs[id].Jobs), "jobs": runs[id].Jobs})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/check-runs/") && annotations[r.URL.Path] != nil:
			list := []map[string]any{}
			for _, message := range annotations[r.URL.Path] {
				list = append(list, map[string]any{"path": ".github", "annotation_level": "failure", "message": message})
			}
			_ = json.NewEncoder(w).Encode(list)
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/runs/%d/artifacts", &id):
			list := []artifact{{ID: 200000 + id, Name: "failed-test-reports"}}
			if bep := runs[id].BazelBEP; bep != nil {
				a := artifact{ID: 100000 + id, Name: "bazel-bep"}
				a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = bep.Identity.RunID, bep.Identity.HeadSHA
				list = append(list, a)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "artifacts": list})
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/artifacts/%d/zip", &id) && id > 100000 && id < 200000:
			windowBEPArchive(t, w, *runs[id-100000].BazelBEP, s.buildOff)
		case r.URL.Path == "/api/v2/merge-bot/staging":
			if query.Get("repo") != "acme/widgets" {
				t.Errorf("journal read for another repository: %s", r.URL)
			}
			s.mu.Lock()
			s.days = append(s.days, query.Get("day"))
			s.mu.Unlock()
			stagings := []stagingRead{}
			for _, staging := range fixture.Journal {
				if staging.StartedAt.Format(time.DateOnly) == query.Get("day") {
					stagings = append(stagings, staging)
				}
			}
			_ = json.NewEncoder(w).Encode(stagingDay{Stagings: stagings})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func sscan(path, format string, id *int64) bool {
	n, err := fmt.Sscanf(path, format, id)
	return err == nil && n == 1 && fmt.Sprintf(format, *id) == path
}

func TestStagingWindowLiveRecordsWhatItReads(t *testing.T) {
	config := writeAuditActions(t, `{"workflow":"verify-group.yml","singleJob":"Verify group","reportJob":"report","buildStep":"Run group tests"}`)
	// fixtureOf renames the window fixture for config. With beside, each run also lists a passed job
	// that builds nothing beside the single job.
	fixtureOf := func(beside bool) stagingWindowRecord {
		fixture := readFixture[stagingWindowRecord](t, "staging", "window-pass")
		for i := range fixture.Pushes {
			for j := range fixture.Pushes[i].Runs {
				run := &fixture.Pushes[i].Runs[j]
				run.Run.Path = ".github/workflows/verify-group.yml"
				run.Jobs[0].Name = "Verify group"
				for k := range run.Jobs[0].Steps {
					if run.Jobs[0].Steps[k].Name == "Build and test" {
						run.Jobs[0].Steps[k].Name = "Run group tests"
					}
				}
				if beside {
					run.Jobs = append(run.Jobs, job{ID: run.Jobs[0].ID + 1, Name: "report", Status: "completed", Conclusion: "success",
						Steps: []runStep{{Name: "Send the test report", Status: "completed", Conclusion: new("success")}}})
					run.JobsTotal = new(len(run.Jobs))
				}
			}
		}
		return fixture
	}
	for _, tc := range []struct {
		name, fail, fault string
		code              int
		buildOff          bool
		hiddenRuns        int
		beside            bool
	}{
		{"pass", "", "PASS: staging", 0, false, 0, false},
		{"pass-with-a-job-beside-the-single-job", "", "PASS: staging", 0, false, 0, true},
		{"run-list-reports-a-run-it-does-not-return", "", "list 1 of their total_count 2", 3, false, 1, false},
		{"build-json-without-shared-cache", "", "artifact bazel-bep of run 9003 invocation invocation-9003-build has no remote cache", 1, true, 0, false},
		{"build-json-without-shared-cache-beside-another-job", "", "artifact bazel-bep of run 9003 invocation invocation-9003-build has no remote cache", 1, true, 0, true},
		{"journal-unreadable", "/api/v2/merge-bot/staging", "Dispatch merge-bot/staging: HTTP 503", 3, false, 0, false},
		{"activity-unreadable", "/repos/acme/widgets/activity", "GitHub GET /repos/acme/widgets/activity", 3, false, 0, false},
		{"runs-unreadable", "/repos/acme/widgets/actions/runs", "HTTP 403", 3, false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := fixtureOf(tc.beside)
			standIn := &windowStandIn{fail: tc.fail, buildOff: tc.buildOff, hiddenRuns: tc.hiddenRuns}
			server := httptest.NewServer(standIn.handler(t, fixture))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "window.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", config, "--repo", "acme/widgets", "--ref-prefix", "automation/merge-bot/",
				"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit %d, want %d: %s%s", replay, tc.code, &stdout, &stderr)
			}
			if tc.code != 0 {
				return
			}
			if want := []string{"2026-12-19", "2026-12-20"}; !slices.Equal(standIn.days, want) {
				t.Errorf("journal days read %v, want %v", standIn.days, want)
			}
			var wantRuns []string
			for _, p := range fixture.Pushes {
				wantRuns = append(wantRuns, strings.TrimPrefix(p.Ref, "refs/heads/")+"@"+p.After)
			}
			if !slices.Equal(standIn.runsReads, wantRuns) {
				t.Errorf("runs read at %v, want each window push's branch and commit %v", standIn.runsReads, wantRuns)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded stagingWindowRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded.RefPrefix != "automation/merge-bot/" || recorded.Repo != "acme/widgets" || !recorded.Since.Equal(fixture.Since) || !recorded.Until.Equal(fixture.Until) {
				t.Errorf("recorded window %s %s %s..%s", recorded.Repo, recorded.RefPrefix, recorded.Since, recorded.Until)
			}
			if recorded.ActivityReadTo == nil || !recorded.ActivityReadTo.Equal(time.Date(2026, 12, 19, 22, 1, 5, 0, time.UTC)) {
				t.Errorf("recorded activity read to %v, want the first entry before the window's start", recorded.ActivityReadTo)
			}
			for _, part := range []struct {
				name      string
				got, want any
			}{{"pushes", recorded.Pushes, fixture.Pushes}, {"journal", recorded.Journal, fixture.Journal}} {
				got, err := json.Marshal(part.got)
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(part.want)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("recorded %s\n%s\nwant\n%s", part.name, got, want)
				}
			}
		})
	}
}

// TestStagingWindowLiveReadsTimeoutAnnotations: the live window reads the check-run annotations
// and run times of a cancelled job, records them, and judges a timeout as the bot does, live and
// in replay.
func TestStagingWindowLiveReadsTimeoutAnnotations(t *testing.T) {
	for _, tc := range []struct {
		name           string
		minutes, limit int
		noCheckRun     bool
		refused        bool
		code           int
		fault          string
	}{
		{"ci-reached-its-time-limit", 100, 100, false, false, 0, "splits 1"},
		{"ci-was-cancelled-before-its-time-limit", 30, 100, false, false, 1, "run 9003's job ci was cancelled before its time limit, and the bot restarts such a run"},
		{"ci-names-no-check-run", 100, 100, true, false, 1, "run 9003's job ci was cancelled before its time limit, and the bot restarts such a run"},
		// A refused annotation read leaves the verdict unread, and ends no other run of the window.
		{"annotations-refused", 100, 100, false, true, 3, "the record holds no check-run annotations of that job to show it: GitHub GET /repos/acme/widgets/check-runs/89003/annotations: HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[stagingWindowRecord](t, "staging", "window-pass")
			r := windowRunOf(t, &fixture, 9003)
			r.Jobs[0].Conclusion, r.Run.Conclusion = "cancelled", "cancelled"
			timeLimited(&r.Jobs[0], tc.minutes, tc.limit)
			want := *r.Jobs[0].Annotations
			if tc.noCheckRun {
				// The bot reads no annotations of a job with no check run, and treats it as cancelled.
				r.Jobs[0].CheckRunURL, want = "", []string{}
			}
			standIn := &windowStandIn{}
			if tc.refused {
				standIn.fail = "/repos/acme/widgets/check-runs/"
			}
			server := httptest.NewServer(standIn.handler(t, fixture))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "window.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", "acme/widgets", "--ref-prefix", "automation/merge-bot/",
				"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			replay := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name + " replay", tc.code, tc.fault}, replay, stdout.String()+stderr.String())
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded stagingWindowRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			got := windowRunOf(t, &recorded, 9003).Jobs[0]
			if tc.refused {
				if got.Annotations != nil {
					t.Fatalf("recorded annotations %v for a job whose check run GitHub refused", *got.Annotations)
				}
				return
			}
			if got.Annotations == nil || !slices.Equal(*got.Annotations, want) || got.StartedAt == nil || got.CompletedAt == nil ||
				!got.StartedAt.Equal(*r.Jobs[0].StartedAt) || !got.CompletedAt.Equal(*r.Jobs[0].CompletedAt) {
				t.Fatalf("recorded job %+v; want the annotations and run times GitHub served", got)
			}
			if other := windowRunOf(t, &recorded, 9001).Jobs[0]; other.Annotations != nil {
				t.Errorf("recorded annotations %v for a job that was not cancelled", *other.Annotations)
			}
		})
	}
}

func TestStagingRecordKindFollowsRefPrefix(t *testing.T) {
	t.Parallel()
	var run stagingRecord
	if err := json.Unmarshal([]byte(`{"repo":"acme/widgets","run":{"id":101}}`), &run); err != nil || run.Window != nil || run.Run.ID != 101 {
		t.Fatalf("run record read as %+v, %v", run, err)
	}
	var window stagingRecord
	if err := json.Unmarshal([]byte(`{"repo":"acme/widgets","ref_prefix":"automation/merge-bot/","pushes":[]}`), &window); err != nil || window.Window == nil || window.Window.RefPrefix != "automation/merge-bot/" {
		t.Fatalf("window record read as %+v, %v", window, err)
	}
	b, err := json.Marshal(window)
	if err != nil || !bytes.Contains(b, []byte(`"ref_prefix":"automation/merge-bot/"`)) || bytes.Contains(b, []byte(`"expected_sha"`)) {
		t.Fatalf("window record written as %s, %v", b, err)
	}
	b, err = json.Marshal(run)
	if err != nil || bytes.Contains(b, []byte(`ref_prefix`)) || !bytes.Contains(b, []byte(`"expected_sha"`)) {
		t.Fatalf("run record written as %s, %v", b, err)
	}
}
