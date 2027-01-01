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
	"strconv"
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
	// windowRedSHA is staging windowS2's commit, whose runs 9002 and 9003 failed.
	windowRedSHA = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	otherSHA     = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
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

func dropStep(r *windowRun, name string) {
	r.Jobs[0].Steps = slices.DeleteFunc(r.Jobs[0].Steps, func(step runStep) bool { return step.Name == name })
}

func addWindowPackageJobs(run *windowRun) {
	run.Jobs = stagingPackageJobs(run.Jobs[0], run.Run.HeadSHA)
	run.JobsTotal = new(len(run.Jobs))
	if run.BazelBEP != nil {
		for index := range run.BazelBEP.Invocations {
			run.BazelBEP.Invocations[index].BEPComplete = true
		}
	}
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
		{"package-jobs-pass-retry-and-split", func(t *testing.T, window *stagingWindowRecord) {
			for _, id := range []int64{9001, 9002, 9003} {
				addWindowPackageJobs(windowRunOf(t, window, id))
			}
		}, 0, "verdicts: passed 1, splits 1"},
		{"package-jobs-partial", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9001)
			addWindowPackageJobs(entry)
			entry.JobsTotal = new(4)
		}, 3, "attempt-1 jobs list 3 of their total_count 4"},
		{"package-jobs-missing-artifact", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9001)
			addWindowPackageJobs(entry)
			entry.BazelBEP = nil
		}, 1, "no bazel-bep artifact of that run and commit"},
		{"package-jobs-missing-test", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9001)
			addWindowPackageJobs(entry)
			entry.Jobs[1].Steps = nil
			entry.BazelBEP.Invocations = entry.BazelBEP.Invocations[:1]
		}, 3, "bazel-bep artifact holds no test invocation"},
		{"package-jobs-missing-build", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9001)
			addWindowPackageJobs(entry)
			entry.BazelBEP.Invocations = entry.BazelBEP.Invocations[1:]
		}, 3, "bazel-bep artifact holds no build invocation"},
		{"package-jobs-incomplete-build", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9001)
			addWindowPackageJobs(entry)
			entry.BazelBEP.Invocations[0].BEPComplete = false
		}, 3, "incomplete Bazel invocation evidence"},
		{"package-jobs-success-before-retry-without-artifact", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9002)
			addWindowPackageJobs(entry)
			entry.Run.Conclusion, entry.Jobs[1].Conclusion = "success", "success"
			entry.Jobs[1].Steps = nil
		}, 1, "ci job succeeded, but the run has no bazel-bep artifact"},
		{"package-jobs-failed-build-only", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9003)
			addWindowPackageJobs(entry)
			entry.BazelBEP.Invocations = entry.BazelBEP.Invocations[:1]
		}, 0, "PASS: staging"},
		{"package-jobs-missing-ci-steps", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9002)
			addWindowPackageJobs(entry)
			entry.Jobs[1].Steps = nil
		}, 3, "attempt-1 job record holds no steps"},
		{"package-jobs-do-not-prove-loss", func(t *testing.T, window *stagingWindowRecord) {
			entry := windowRunOf(t, window, 9002)
			setSteps(entry, "failure", map[string]string{"Run actions/checkout": "success", "Run actions/upload-artifact": "failure"})
			addWindowPackageJobs(entry)
		}, 1, "shows no failed step before"},
		{"red-group-lands", func(t *testing.T, w *stagingWindowRecord) {
			s := windowStagingOf(t, w, windowS2)
			s.Verdict, s.TestedAt = "lands", s.EndedAt
		}, 0, "lands 1"},
		{"red-group-leaves", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "leaves" }, 0, "leaves 1"},
		{"red-group-unknown", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "unknown" }, 0, "unknown 1"},
		{"cause-verdict-not-ready", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS2).Verdict = "not_ready" }, 0, "not_ready 1"},
		{"lost-run-job-cancelled", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "cancelled", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": "cancelled"})
		}, 0, "PASS: staging"},
		{"lost-run-runner-lost", func(t *testing.T, w *stagingWindowRecord) {
			setSteps(windowRunOf(t, w, 9002), "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success", "Build and test": ""})
		}, 0, "PASS: staging"},
		// A job cancelled, or whose runner died, before "Build and test" started lists the other
		// steps and not that one. A lost run and a last run that no verdict
		// rests on show their loss; a run that a verdict rests on, a failed step and a passing run
		// still need the step.
		{"lost-run-cancelled-before-build-and-test", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9002)
			setSteps(r, "cancelled", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success"})
			dropStep(r, "Build and test")
		}, 0, "PASS: staging"},
		{"lost-run-runner-lost-before-build-and-test", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9002)
			setSteps(r, "failure", map[string]string{"Run actions/checkout": "success", "Run ./.github/actions/setup-bazel": "success"})
			dropStep(r, "Build and test")
		}, 0, "PASS: staging"},
		{"last-run-cancelled-before-build-and-test-cancelled-three-times", func(t *testing.T, w *stagingWindowRecord) {
			windowStagingOf(t, w, windowS2).Verdict = "cancelled_three_times"
			r := windowRunOf(t, w, 9003)
			setSteps(r, "cancelled", nil)
			r.Run.Conclusion, r.BazelBEP = "cancelled", nil
			dropStep(r, "Build and test")
		}, 0, "cancelled_three_times 1"},
		{"split-run-cancelled-before-build-and-test", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9003)
			setSteps(r, "cancelled", nil)
			r.Run.Conclusion, r.BazelBEP = "cancelled", nil
			dropStep(r, "Build and test")
		}, 3, `run 9003's attempt-1 job "ci" does not record the configured "Build and test" step`},
		{"lost-run-failed-step-without-build-and-test", func(t *testing.T, w *stagingWindowRecord) { dropStep(windowRunOf(t, w, 9002), "Build and test") }, 3,
			`run 9002's attempt-1 job "ci" does not record the configured "Build and test" step`},
		{"passing-run-without-build-and-test", func(t *testing.T, w *stagingWindowRecord) { dropStep(windowRunOf(t, w, 9001), "Build and test") }, 3,
			`run 9001's attempt-1 job "ci" does not record the configured "Build and test" step`},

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
		}, 1, `the journal records run 9002 lost and it has no bazel-bep artifact, but its attempt-1 job record shows no failed step before "Build and test", no cancelled job and no lost runner`},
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
			// The bot gave push 2 up for its ci job, which failed, and pushed the commit a third time.
			s.Pushes[1].Cancel = &stagingPushCancel{Reason: new("outside_cancel"), Works: []stagingPushCancelWork{{Work: "ci", Run: 9003, ObservedAt: time.Date(2026, 12, 20, 12, 29, 55, 0, time.UTC)}}}
			s.Pushes = append(s.Pushes, stagingPushRead{N: 3, Ref: ref(windowS2, 3), Reason: "outside_cancel", Run: 9004,
				IntendedAt: time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC), SentAt: new(time.Date(2026, 12, 20, 12, 30, 5, 0, time.UTC))})
		}, 1, "staging " + windowS2 + " has not settled by the window's end: it pushed " + ref(windowS2, 3) + " at 2026-12-20T12:30:05Z, after 2026-12-20T12:00:00Z"},
		{"run-lists-job-other-than-ci", func(t *testing.T, w *stagingWindowRecord) { windowRunOf(t, w, 9001).Jobs[0].Name = "ci-ok" }, 1,
			"run 9001 lists the jobs [ci-ok], not one job named ci"},
		{"run-lists-second-job", func(t *testing.T, w *stagingWindowRecord) {
			r := windowRunOf(t, w, 9001)
			r.Jobs = append(r.Jobs, job{ID: 79101, Name: "main-cache", Status: "completed", Conclusion: "success"})
			r.JobsTotal = new(2)
		}, 1, "run 9001 lists the jobs [ci main-cache], not one job named ci"},
		{"failed-run-recorded-as-passed", func(t *testing.T, w *stagingWindowRecord) {
			s := windowStagingOf(t, w, windowS2)
			s.Verdict, s.TestedAt = "passed", s.EndedAt
		}, 1,
			"the journal records staging " + windowS2 + "'s verdict passed, but run 9003's commit has no pass by its listed checks: listed check ci failed at staging commit " + windowRedSHA},
		{"passed-run-recorded-as-splits", func(t *testing.T, w *stagingWindowRecord) { windowStagingOf(t, w, windowS1).Verdict = "splits" }, 1,
			"the journal records staging " + windowS1 + "'s verdict splits, but every listed check passed at run 9001's commit " + windowSHA},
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
			if fails, unknowns := windowFindings(text); tc.code != 0 && len(fails)+len(unknowns) != 1 && !slices.Contains(severalFindings, tc.name) {
				t.Errorf("%s gives %d findings, want its one fault alone: %s", tc.name, len(fails)+len(unknowns), text)
			}
		})
	}
}

// TestStagingWindowJudgesAPushAnotherFollowed: where the bot pushed a staging again, the journal
// records how the earlier push ended: the bot's sight of its run's end (completed_at) and its
// cancel, each lost work with the time the bot stored it. The bot gave the push up at the earliest
// of those times, and the window judges each work by what the bot could see then (#20564 mergebot
// githubGroupTester.step): start, once the start grace ended with no listed check running; the end
// of a workflow or a job, by GitHub's run and its jobs; a work the bot names only once its wait for
// the listed checks ended, by that wait; and runs_again, where no listed check still waited and one
// had failed. The recording holds no check wait yet, so a give-up that passes only after it is
// UNKNOWN. The window fixture's staging S2 was pushed twice: push 1, sent at 02:01:05, ran run 9002,
// whose ci job failed at its checkout at 02:03:00; the bot saw the run end at 02:03:05, gave the
// push up at 02:09:55 with the lost work ci, and push 2 followed at 02:10.
func TestStagingWindowJudgesAPushAnotherFollowed(t *testing.T) {
	t.Parallel()
	at := func(clock string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-12-20T"+clock+"Z")
		if err != nil {
			panic(err)
		}
		return v
	}
	type edit = func(*testing.T, *stagingWindowRecord)
	push := func(t *testing.T, w *stagingWindowRecord, n int) *stagingPushRead {
		t.Helper()
		return &windowStagingOf(t, w, windowS2).Pushes[n-1]
	}
	// gaveUp gives push 1 a cancel of reason, each of whose works the bot stored at clock.
	gaveUp := func(reason, clock string, works ...string) edit {
		return func(t *testing.T, w *stagingWindowRecord) {
			c := &stagingPushCancel{Reason: &reason, Works: []stagingPushCancelWork{}}
			for _, work := range works {
				c.Works = append(c.Works, stagingPushCancelWork{Work: work, Run: 9002, ObservedAt: at(clock)})
			}
			push(t, w, 1).Cancel = c
		}
	}
	// noReason reads Dispatch's null reason into push 1's cancel, as the recording reads lost work
	// that an earlier build stored with no reason.
	noReason := func(t *testing.T, w *stagingWindowRecord) {
		if err := json.Unmarshal([]byte("null"), &push(t, w, 1).Cancel.Reason); err != nil {
			t.Fatal(err)
		}
	}
	and := func(edits ...edit) edit {
		return func(t *testing.T, w *stagingWindowRecord) {
			for _, e := range edits {
				e(t, w)
			}
		}
	}
	// unbound is push 1 with no run the bot bound and no end of it; uncompleted is push 1 with its
	// run and no end of it.
	unbound := func(t *testing.T, w *stagingWindowRecord) { p := push(t, w, 1); p.Run, p.CompletedAt = 0, nil }
	uncompleted := func(t *testing.T, w *stagingWindowRecord) { push(t, w, 1).CompletedAt = nil }
	// later sends push 2 at 02:11:40, so that push 1 ends after its start grace.
	later := func(t *testing.T, w *stagingWindowRecord) {
		p := push(t, w, 2)
		p.IntendedAt, p.SentAt = at("02:11:35"), new(at("02:11:40"))
	}
	// lateRun starts run 9002, and its ci check run 79002, at 02:12 and ends them at 02:13.
	lateRun := func(t *testing.T, w *stagingWindowRecord) {
		r := windowRunOf(t, w, 9002)
		r.Run.CreatedAt, r.Run.UpdatedAt = at("02:12:00"), at("02:13:00")
		for i := range w.Pushes {
			for j := range w.Pushes[i].Runs {
				if c := w.Pushes[i].Runs[j].Checks; c != nil {
					for k := range c.Runs {
						if c.Runs[k].ID == 79002 {
							c.Runs[k].StartedAt, c.Runs[k].CompletedAt = new(at("02:12:00")), new(at("02:13:00"))
						}
					}
				}
			}
		}
	}
	runsAgain := func(t *testing.T, w *stagingWindowRecord) { push(t, w, 2).Reason = "runs_again" }
	packageJobs := func(t *testing.T, w *stagingWindowRecord) { addWindowPackageJobs(windowRunOf(t, w, 9002)) }
	runsUnread := func(t *testing.T, w *stagingWindowRecord) {
		i := slices.IndexFunc(w.Pushes, func(p windowPush) bool { return p.branch() == "automation/merge-bot/"+windowS2+"/1" })
		w.Pushes[i].Runs = nil
	}
	const checksWork, jobsWork = "the listed checks could not be read", "the push run's jobs could not be read"
	gave := func(clock, work string) string {
		return fmt.Sprintf("the bot gave up push 1 of staging %s at 2026-12-20T%sZ for work %q", windowS2, clock, work)
	}
	recording := "the recording of push 1 of staging " + windowS2
	grace := ", before the start grace ended at 2026-12-20T02:11:05Z, 10m0s after its send at 2026-12-20T02:01:05Z"
	for _, tc := range []struct {
		name  string
		edit  edit
		code  int
		lines int
		want  string
	}{
		// UNKNOWN at #20111's head, which judged no such push.
		{"the fixture's lost ci job", nil, 0, 0, "PASS: staging"},
		{"start after the grace, the run starting later", and(gaveUp("outside_cancel", "02:11:30", "start"), unbound, later, lateRun), 0, 0, "PASS: staging"},
		{"runs again once ci failed", and(gaveUp("runs_again", "02:09:55", "//pkg:flaky_test"), runsAgain), 0, 0, "PASS: staging"},

		{"start before the grace", and(gaveUp("outside_cancel", "02:08:00", "start"), unbound), 1, 1, gave("02:08:00", "start") + grace},
		{"runs again while ci still ran", and(gaveUp("runs_again", "02:02:30", "//pkg:flaky_test"), runsAgain), 1, 1,
			"the bot tested the commit of push 1 of staging " + windowS2 + " again at 2026-12-20T02:02:30Z as runs_again, but a listed check still waited then: " +
				"listed check ci had not ended by 2026-12-20T02:02:30Z at staging commit " + windowRedSHA + ": check run 79002 of App 15368 completed at 2026-12-20T02:03:00Z"},
		{"an unread work before the run ended", gaveUp("outside_cancel", "02:02:30", jobsWork), 1, 1,
			gave("02:02:30", jobsWork) + ", before its wait for the listed checks began at 2026-12-20T02:03:00Z, when run 9002 ended on GitHub"},
		{"an unread work whose reason an earlier build did not store, not runs_again", and(gaveUp("runs_again", "02:02:30", jobsWork), noReason), 1, 1,
			gave("02:02:30", jobsWork) + ", before its wait for the listed checks began at 2026-12-20T02:03:00Z, when run 9002 ended on GitHub"},
		{"an unread work of a run the bot never bound, before the grace", and(gaveUp("outside_cancel", "02:08:00", checksWork), unbound), 1, 1,
			gave("02:08:00", checksWork) + grace + ", and the recording holds no end of its run"},
		{"a workflow end the run does not show", gaveUp("outside_cancel", "02:09:55", "workflow (cancelled)"), 1, 1,
			gave("02:09:55", "workflow (cancelled)") + ", but run 9002 of the push concluded failure"},
		{"a job work the job does not show", and(gaveUp("outside_cancel", "02:09:55", "ci", "package-part"), packageJobs), 1, 1,
			gave("02:09:55", "package-part") + ", but job package-part of run 9002 concluded skipped, which is no lost or cancelled work"},

		{"no check wait", gaveUp("outside_cancel", "02:09:55", checksWork), 3, 1,
			recording + " has no check_wait, so whether the bot gave it up at 2026-12-20T02:09:55Z for work \"" + checksWork + "\" only after its wait, twice the check wait from 2026-12-20T02:03:00Z, is unread"},
		{"no cancel", func(t *testing.T, w *stagingWindowRecord) { push(t, w, 1).Cancel = nil }, 3, 1,
			recording + " has no cancel, so why and when the bot tested its commit again is unread"},
		{"no end of a run the bot bound", and(gaveUp("outside_cancel", "02:11:30", checksWork), uncompleted, later), 3, 1,
			recording + " has no completed_at, so whether the bot gave it up at 2026-12-20T02:11:30Z for work \"" + checksWork + "\" only after its wait is unread"},
		{"GitHub's run of the push unread", and(gaveUp("outside_cancel", "02:03:02", jobsWork), runsUnread), 3, 2,
			gave("02:03:02", jobsWork) + ", before the recording's completed_at 2026-12-20T02:03:05Z, and the runs at the push of automation/merge-bot/" + windowS2 +
				"/1 were not read in full, so whether its wait had begun then is unread"},
		{"a work this check does not judge", gaveUp("outside_cancel", "02:09:55", "no listed check ended with success"), 3, 1,
			gave("02:09:55", "no listed check ended with success") + ", which names no job of run 9002 and no listed check that the bot waited for then, so this check cannot judge it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := readFixture[stagingWindowRecord](t, "staging", "window-pass")
			if tc.edit != nil {
				tc.edit(t, &w)
			}
			code, text := runStagingWindow(t, w)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, text)
			lines := 0
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ") {
					lines++
				}
			}
			if lines != tc.lines {
				t.Errorf("%d FAIL and UNKNOWN lines, want %d: %s", lines, tc.lines, text)
			}
		})
	}
}

// TestStagingWindowRunsAgainOnARedRun: the bot tests the commit again as runs_again only from a red
// run (#20564 mergebot checksJudgement.State and judgeStagingChecksRun): a listed check failed,
// whatever other listed check still runs, as the bot waits for none once one failed; or the run
// ended at a job's time limit (the push's timed_out) where no listed check still waits and not
// every one passed. Push 1 of staging S2 ran run 9002, whose ci ended at 02:03, and the bot tested
// the commit again at 02:09:55.
func TestStagingWindowRunsAgainOnARedRun(t *testing.T) {
	t.Parallel()
	again := "the bot tested the commit of push 1 of staging " + windowS2 + " again at 2026-12-20T02:09:55Z as runs_again"
	// runsAgain gives push 1 a runs_again cancel at 02:09:55 and timedOut as the jobs that timed
	// out, and push 2 the reason runs_again.
	runsAgain := func(timedOut ...string) func(record map[string]any) {
		return func(record map[string]any) {
			pushes := windowJournalOf(t, record, windowS2)["pushes"].([]any)
			first := pushes[0].(map[string]any)
			first["cancel"] = map[string]any{"reason": "runs_again",
				"works": []any{map[string]any{"work": "//pkg:flaky_test", "run": 9002, "observed_at": "2026-12-20T02:09:55Z"}}}
			if len(timedOut) > 0 {
				first["timed_out"] = timedOut
			}
			pushes[1].(map[string]any)["reason"] = "runs_again"
		}
	}
	// timeLimit is runsAgain where run 9002 ended at its ci job's time limit: the run cancelled, the
	// job timed_out, and the push's timed_out names it.
	timeLimit := func(record map[string]any) {
		runsAgain("ci")(record)
		r := windowRunMap(t, record, 9002)
		r["run"].(map[string]any)["conclusion"] = "cancelled"
		r["jobs"].([]any)[0].(map[string]any)["conclusion"] = "timed_out"
	}
	// ciAt9002 sets the conclusion of the ci check run of run 9002.
	ciAt9002 := func(conclusion string) func(checks map[int64]map[string]any) {
		return func(checks map[int64]map[string]any) {
			checks[9002]["check_runs"].([]any)[0].(map[string]any)["conclusion"] = conclusion
		}
	}
	for _, tc := range []struct {
		name   string
		record func(record map[string]any)
		checks func(checks map[int64]map[string]any)
		code   int
		want   string
	}{
		{"ci failed while lint still ran", runsAgain(), func(checks map[int64]map[string]any) {
			appendRule(checks[9002], "lint", 15368)
			appendRun(checks[9002], windowCheckRun(92, "lint", windowRedSHA, 15368, 9002, "in_progress", "", "2026-12-20T02:01:10Z", ""))
		}, 0, "verdicts: passed 1, splits 1"},
		{"a job's time limit where ci ended with no result", timeLimit, ciAt9002("cancelled"), 0, "verdicts: passed 1, splits 1"},
		{"a job's time limit where every listed check passed", timeLimit, ciAt9002("success"), 1, again + ", but every listed check had passed then"},
		{"ci ended with no result and no job's time limit", runsAgain(), ciAt9002("cancelled"), 1,
			again + ", but no listed check had failed then: listed check ci ended with no result at staging commit " + windowRedSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecordOf(t, tc.record, tc.checks)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

func TestStagingWindowReplaySelectors(t *testing.T) {
	const since = "2026-12-20T00:00:00Z"
	const until = "2026-12-20T12:00:00Z"
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"another prefix", []string{"--ref-prefix", "another/prefix/"}, 3, `--ref-prefix "another/prefix/" differs from the recorded ref-prefix "automation/merge-bot/"`},
		{"another start", []string{"--since", until}, 3, `--since "` + until + `" differs from the recorded since "` + since + `"`},
		{"another end", []string{"--until", since}, 3, `--until "` + since + `" differs from the recorded until "` + until + `"`},
		{"invalid start", []string{"--since", "yesterday"}, 2, "--since must use RFC 3339"},
		{"a window has no selected run", []string{"--run", "9001"}, 3, `--run "9001" differs from the window record, which has no recorded run`},
		{"a window has no expected SHA", []string{"--sha", windowSHA}, 3, `--sha "` + windowSHA + `" differs from the window record, which has no recorded sha`},
		{"a window has no forbidden job", []string{"--forbid-job", "ci"}, 3, `--forbid-job "ci" differs from the window record, which has no recorded forbid-job`},
		{"empty prefix", []string{"--ref-prefix="}, 2, "--ref-prefix must end in /"},
		{"empty start", []string{"--since="}, 2, "--since must use RFC 3339"},
		{"empty end", []string{"--until="}, 2, "--until must use RFC 3339"},
		{"empty work step", []string{"--build-step="}, 2, "--build-step must name a work step"},
		{"empty bot login", []string{"--bot-login="}, 2, "--bot-login must name"},
		{"zero bot user ID", []string{"--bot-user-id=0"}, 2, "--bot-user-id must be"},
		{"matching selectors", []string{"--ref-prefix", "automation/merge-bot/", "--since", since, "--until", until}, 0, "PASS: staging"},
		{"same instants with offsets", []string{"--since", "2026-12-19T19:00:00-05:00", "--until", "2026-12-20T13:00:00+01:00"}, 0, "PASS: staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", "testdata/staging/window-pass.json"}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(args, tc.args...), &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// severalFindings are the cases of TestStagingWindowFromFile whose fault gives more than one line.
// In the two lost-run cases whose ci job succeeded, the bot also gave push 1 of staging S2 up for
// that job as lost work, which its success does not show.
var severalFindings = []string{"restart-after-window-end", "two-ci-runs-at-one-push", "a-ref-prefix-that-matches-no-recorded-push", "package-jobs-missing-test",
	"split-run-cancelled-before-build-and-test", "lost-run-failed-step-without-build-and-test",
	"lost-run-build-and-test-succeeded-without-artifact", "package-jobs-success-before-retry-without-artifact"}

func TestStagingWindowArguments(t *testing.T) {
	t.Parallel()
	window := append([]string{"staging", "--build-step", "Build and test", "--repo", "acme/widgets", "--ref-prefix", "automation/merge-bot/", "--github-api", "http://127.0.0.1:1"}, legionBotFlags()...)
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

func windowBEPArchive(t *testing.T, w http.ResponseWriter, evidence stagingCache, buildOff, uncached bool) {
	t.Helper()
	z := zip.NewWriter(w)
	invocations := slices.Clone(evidence.Invocations)
	for i := range invocations {
		if uncached || (buildOff && i == 0 && len(invocations) > 1) {
			invocations[i].Options = maps.Clone(invocations[i].Options)
			delete(invocations[i].Options, "remote_cache")
		}
		if uncached {
			delete(invocations[i].Options, "remote_upload_local_results")
		}
	}
	if len(invocations) > 1 {
		writeWindowStream(t, z, "build.json", invocations[:1])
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
		if invocation.BEPComplete {
			if err := bep.Encode(map[string]any{"finished": map[string]any{"exitCode": map[string]any{"name": "SUCCESS", "code": 0}}, "lastMessage": true}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

type windowStandIn struct {
	mu          sync.Mutex
	days        []string
	runsReads   []string
	fail        string
	buildOff    bool
	uncached    bool
	artifact    string
	hiddenJobs  int
	partialRuns bool
	hiddenRuns  int
	rulesReads  int
}

func (s *windowStandIn) handler(t *testing.T, fixture stagingWindowRecord) http.HandlerFunc {
	t.Helper()
	activity := func(ref, after, kind, at string) map[string]any {
		return map[string]any{"ref": ref, "after": after, "activity_type": kind, "timestamp": at, "actor": standInBot}
	}
	pushJSON := func(p windowPush) map[string]any {
		return map[string]any{"ref": p.Ref, "after": p.After, "activity_type": p.Type, "timestamp": p.Timestamp.Format(time.RFC3339), "actor": p.Actor}
	}
	runs := map[int64]windowRun{}
	// checks is what the fixture records at each commit a run tested, which the spec R21 reads
	// are answered from, so a live read records what the fixture holds.
	checks := map[string]*stagingChecks{}
	for _, p := range fixture.Pushes {
		for _, r := range p.Runs {
			runs[r.Run.ID] = r
			if r.Checks != nil && checks[r.Run.HeadSHA] == nil {
				checks[r.Run.HeadSHA] = r.Checks
			}
		}
	}
	var rules []branchRule
	for _, c := range checks {
		rules = c.Rules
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
		case r.URL.Path == "/repos/acme/widgets/actions/runs" && query.Get("branch") == "":
			// GitHub's list of the Actions runs at a commit, of any branch, as the fixture records it.
			list := []actionsRunAt{}
			if c := checks[query.Get("head_sha")]; c != nil && c.ActionsRuns != nil {
				list = c.ActionsRuns
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "workflow_runs": list})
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
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list) + s.hiddenRuns, "incomplete_results": s.partialRuns, "workflow_runs": list})
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/runs/%d/attempts/1/jobs", &id):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs[id].Jobs) + s.hiddenJobs, "jobs": runs[id].Jobs})
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/runs/%d/artifacts", &id):
			list := []artifact{{ID: 200000 + id, Name: "failed-test-reports"}}
			if bep := runs[id].BazelBEP; bep != nil {
				name := s.artifact
				if name == "" {
					name = "bazel-bep"
				}
				a := artifact{ID: 100000 + id, Name: name}
				a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = bep.Identity.RunID, bep.Identity.HeadSHA
				list = append(list, a)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "artifacts": list})
		case sscan(r.URL.Path, "/repos/acme/widgets/actions/artifacts/%d/zip", &id) && id > 100000 && id < 200000:
			windowBEPArchive(t, w, *runs[id-100000].BazelBEP, s.buildOff, s.uncached)
		case r.URL.Path == "/repos/acme/widgets":
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "acme/widgets", "default_branch": "main"})
		case r.URL.Path == "/repos/acme/widgets/rulesets":
			// The rulesets as GitHub lists them, each unchanged since before the window.
			list := []dayRuleset{}
			for _, rs := range fixture.Rulesets {
				rs.Versions = nil
				list = append(list, rs)
			}
			_ = json.NewEncoder(w).Encode(list)
		case sscan(r.URL.Path, "/repos/acme/widgets/rulesets/%d", &id):
			for _, rs := range fixture.Rulesets {
				if rs.ID == id && len(rs.Versions) > 0 {
					_ = json.NewEncoder(w).Encode(rs.Versions[len(rs.Versions)-1].State)
					return
				}
			}
			http.NotFound(w, r)
		case r.URL.Path == "/repos/acme/widgets/rules/branches/main":
			s.mu.Lock()
			s.rulesReads++
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(rules)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/commits/"), "/check-runs")
			list := []commitCheckRun{}
			if c := checks[sha]; c != nil {
				list = c.Runs
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "check_runs": list})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/commits/") && strings.HasSuffix(r.URL.Path, "/statuses"):
			_ = json.NewEncoder(w).Encode([]any{})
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

func TestStagingWindowConfiguredRepository(t *testing.T) {
	const prefix = "verification/stages/"
	const workflow = ".github/workflows/ci.yaml"
	const jobName = "ci"
	const stepName = "Build and test"
	const artifactName = "bazel-bep"
	bot := runActor{Login: "example-ci[bot]", ID: 901234}
	for _, tc := range []struct {
		name, wrong, diagnostic string
		hiddenJobs              int
		partialRuns             bool
		code                    int
	}{
		{name: "configured identities", diagnostic: "PASS: staging"},
		{name: "wrong workflow", wrong: "workflow", diagnostic: "not " + workflow, code: 1},
		{name: "wrong job", wrong: "job", diagnostic: "not one job named " + jobName, code: 1},
		// UNKNOWN, not FAIL: a job that records no step of the configured name leaves the work step
		// unread, and this check reports what it cannot read as unread.
		{name: "wrong step is unread, not failed", wrong: "step", diagnostic: "does not record the configured " + strconv.Quote(stepName) + " step", code: 3},
		{name: "wrong artifact", wrong: "artifact", diagnostic: "has no " + artifactName, code: 1},
		{name: "wrong actor", wrong: "actor", diagnostic: "not example-ci[bot] (901234)", code: 1},
		{name: "partial job list", hiddenJobs: 1, diagnostic: "total_count", code: 3},
		{name: "incomplete run list", partialRuns: true, diagnostic: "incomplete_results", code: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[stagingWindowRecord](t, "staging", "window-pass")
			replace := func(ref string) string { return strings.Replace(ref, "automation/merge-bot/", prefix, 1) }
			for i := range fixture.Pushes {
				p := &fixture.Pushes[i]
				p.Ref, p.Actor = replace(p.Ref), &bot
				for j := range p.Runs {
					r := &p.Runs[j]
					r.Run.Path, r.Run.HeadBranch, r.Run.Actor = workflow, replace(r.Run.HeadBranch), &bot
					r.Run.HeadRepository.FullName = "acme/widgets"
					if r.Checks != nil {
						for k := range r.Checks.ActionsRuns {
							r.Checks.ActionsRuns[k].HeadBranch = replace(r.Checks.ActionsRuns[k].HeadBranch)
						}
					}
					r.Jobs[0].Name = jobName
					for k := range r.Jobs[0].Steps {
						if r.Jobs[0].Steps[k].Name == "Build and test" {
							r.Jobs[0].Steps[k].Name = stepName
						}
					}
				}
			}
			for i := range fixture.Journal {
				for j := range fixture.Journal[i].Pushes {
					p := &fixture.Journal[i].Pushes[j]
					p.Ref = replace(p.Ref)
				}
			}
			r := windowRunOf(t, &fixture, 9001)
			standIn := &windowStandIn{hiddenJobs: tc.hiddenJobs, partialRuns: tc.partialRuns}
			switch tc.wrong {
			case "workflow":
				r.Run.Path = ".github/workflows/other.yml"
			case "job":
				r.Jobs[0].Name = "some other job"
			case "step":
				for i := range r.Jobs[0].Steps {
					if r.Jobs[0].Steps[i].Name == stepName {
						r.Jobs[0].Steps[i].Name = "some other step"
					}
				}
			case "artifact":
				standIn.artifact = "some-other-artifact"
			case "actor":
				r.Run.Actor = &runActor{Login: bot.Login, ID: 901235}
			}
			server := httptest.NewServer(standIn.handler(t, fixture))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "window.json")
			actions := writeAuditActions(t, fmt.Sprintf(`{"workflow":%q,"singleJob":%q,"buildStep":%q}`, strings.TrimPrefix(workflow, ".github/workflows/"), jobName, stepName))
			args := []string{"staging", "--repo", "acme/widgets", "--ref-prefix", prefix,
				"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z",
				"--actions-config", actions, "--shared-cache", "required",
				"--bot-login", bot.Login, "--bot-user-id", "901234", "--github-api", server.URL, "--record", record}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.diagnostic}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			replay := []string{"staging", "--from-file", record}
			code = run(t.Context(), replay, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.diagnostic}, code, stdout.String()+stderr.String())
			if tc.code == 0 {
				stdout.Reset()
				stderr.Reset()
				code = run(t.Context(), append(replay, "--bot-login", "another-ci[bot]"), &stdout, &stderr)
				checkResult(t, fixtureCase{"replay bot mismatch", 3, "--bot-login"}, code, stdout.String()+stderr.String())
			}
		})
	}
}

func sscan(path, format string, id *int64) bool {
	n, err := fmt.Sscanf(path, format, id)
	return err == nil && n == 1 && fmt.Sprintf(format, *id) == path
}

func TestStagingWindowLiveRecordsWhatItReads(t *testing.T) {
	fixture := readFixture[stagingWindowRecord](t, "staging", "window-pass")
	config := "testdata/staging/actions.json"
	addWindowPackageJobs(windowRunOf(t, &fixture, 9001))
	for _, tc := range []struct {
		name, fail, fault string
		code              int
		buildOff          bool
		hiddenRuns        int
		sharedCache       string
	}{
		{"pass", "", "PASS: staging", 0, false, 0, ""},
		{"run-list-reports-a-run-it-does-not-return", "", "list 1 of their total_count 2", 3, false, 1, ""},
		{"build-json-without-shared-cache", "", "artifact bazel-bep of run 9003 invocation invocation-9003-build has no remote cache", 1, true, 0, ""},
		{"shared-cache-under-none", "", "artifact bazel-bep of run 9003 invocation invocation-9003 names the remote cache grpc://cache.example.internal:9092, and no shared cache is configured", 1, false, 0, "none"},
		{"journal-unreadable", "/api/v2/merge-bot/staging", "Dispatch merge-bot/staging: HTTP 503", 3, false, 0, ""},
		{"activity-unreadable", "/repos/acme/widgets/activity", "GitHub GET /repos/acme/widgets/activity", 3, false, 0, ""},
		{"runs-unreadable", "/repos/acme/widgets/actions/runs", "HTTP 403", 3, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standIn := &windowStandIn{fail: tc.fail, buildOff: tc.buildOff, hiddenRuns: tc.hiddenRuns}
			server := httptest.NewServer(standIn.handler(t, fixture))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "window.json")
			var stdout, stderr bytes.Buffer
			setting := "required"
			if tc.sharedCache != "" {
				setting = tc.sharedCache
			}
			args := append([]string{"staging", "--actions-config", config, "--shared-cache", setting, "--repo", "acme/widgets", "--ref-prefix", "automation/merge-bot/",
				"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z", "--github-api", server.URL, "--record", record}, legionBotFlags()...)
			code := run(t.Context(), args, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			replay := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr)
			if replay != code {
				t.Fatalf("replay exit %d, want the live exit %d: %s%s", replay, code, &stdout, &stderr)
			}
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, replay, stdout.String()+stderr.String())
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
			if standIn.rulesReads != 1 {
				t.Errorf("the default branch's rules read %d times, want once for the window", standIn.rulesReads)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded stagingWindowRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if len(recorded.Rulesets) != len(fixture.Rulesets) || len(recorded.Rulesets) == 0 || len(recorded.Rulesets[0].Versions) != 1 || recorded.Rulesets[0].Versions[0].State == nil {
				t.Errorf("recorded rulesets %+v, want the fixture's one ruleset with its state", recorded.Rulesets)
			}
			if recorded.RefPrefix != "automation/merge-bot/" || recorded.Repo != "acme/widgets" || !recorded.Since.Equal(fixture.Since) || !recorded.Until.Equal(fixture.Until) {
				t.Errorf("recorded window %s %s %s..%s", recorded.Repo, recorded.RefPrefix, recorded.Since, recorded.Until)
			}
			if recorded.ActivityReadTo == nil || !recorded.ActivityReadTo.Equal(time.Date(2026, 12, 19, 22, 1, 5, 0, time.UTC)) {
				t.Errorf("recorded activity read to %v, want the first entry before the window's start", recorded.ActivityReadTo)
			}
			// The live read stamps the checks with the clock as it read them; the fixture holds the
			// time of its own read. Each run's checks must hold a time, and the rest must be the
			// fixture's.
			for i := range recorded.Pushes {
				for j := range recorded.Pushes[i].Runs {
					checks := recorded.Pushes[i].Runs[j].Checks
					if checks == nil || i >= len(fixture.Pushes) || j >= len(fixture.Pushes[i].Runs) || fixture.Pushes[i].Runs[j].Checks == nil {
						continue
					}
					if checks.ReadAt == nil || checks.ReadAt.IsZero() {
						t.Errorf("the checks of run %d record no time of their read", recorded.Pushes[i].Runs[j].Run.ID)
					}
					checks.ReadAt = fixture.Pushes[i].Runs[j].Checks.ReadAt
				}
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

// TestStagingWindowWithoutSharedCacheFlagJudgesUnderNone: the window line with no --shared-cache
// reads CI that runs Bazel with no shared remote cache, passes, and records none. The same
// evidence under required still fails for the missing cache.
func TestStagingWindowWithoutSharedCacheFlagJudgesUnderNone(t *testing.T) {
	fixture := readFixture[stagingWindowRecord](t, "staging", "window-pass")
	for _, tc := range []struct {
		name, fault, recorded string
		flags                 []string
		code                  int
	}{
		{"no-flag", "PASS: staging", "none", nil, 0},
		{"required", "has no remote cache", "required", []string{"--shared-cache", "required"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer((&windowStandIn{uncached: true}).handler(t, fixture))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "window.json")
			args := append([]string{"staging", "--actions-config", "testdata/staging/actions.json", "--repo", "acme/widgets", "--ref-prefix", "automation/merge-bot/",
				"--since", "2026-12-20T00:00:00Z", "--until", "2026-12-20T12:00:00Z"}, tc.flags...)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(append(args, legionBotFlags()...), "--github-api", server.URL, "--record", record), &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, stdout.String()+stderr.String())
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded stagingWindowRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded.SharedCache != tc.recorded {
				t.Errorf("record names shared cache %q, want %q", recorded.SharedCache, tc.recorded)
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
