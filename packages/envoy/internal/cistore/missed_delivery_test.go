package cistore

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type missedRig struct {
	*heldRig
	fake *clocktest.Fake
}

func newMissedRig(t *testing.T, options ...Option) *missedRig {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC))
	return &missedRig{heldRig: newHeldRig(t, append([]Option{WithClock(fake), WithVerify(false)}, options...)...), fake: fake}
}

func actionsRun(h head, name string, id uint64, suite, started, ended string) contracts.CIObservation {
	run := contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		AppID: contracts.GithubActionsAppID, CheckName: name, CheckRunID: id, SuiteID: suite,
		URL:    fmt.Sprintf("https://example-host/runs/%d", id),
		Status: "in_progress", StartedAt: started, ObservedAt: started,
	}
	if ended != "" {
		run.Status, run.Conclusion, run.CompletedAt, run.ObservedAt = "completed", "success", ended, ended
	}
	return run
}

func completedSuite(h head, suite string, count int, updated string) contracts.CIObservation {
	observation := suiteObservation(h, suite, contracts.GithubActionsAppID, "completed", "success", updated)
	observation.SuiteLatestRuns, observation.SuiteNoRuns = count, false
	return observation
}

func (r *missedRig) attempt(h head, suite string, n int, started string) {
	r.t.Helper()
	if _, err := r.store.RecordSuiteEvent(r.t.Context(), contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: suite, Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "48668129" + suite,
		Attempt: n, RunStartedAt: started,
	}); err != nil {
		r.t.Fatalf("record attempt %d of suite %s: %v", n, suite, err)
	}
}

func (r *missedRig) job(h head, id uint64, n int) {
	r.t.Helper()
	if _, err := r.store.NoteJobAttempt(r.t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: id, Attempt: n}); err != nil {
		r.t.Fatalf("note job %d in attempt %d: %v", id, n, err)
	}
}

// answer folds a repair answer, which names no pull request, onto the records of its commit. The
// store finds those in its copy of the bucket, so answer first waits for the copy to hold the record
// that the bucket holds: an answer that came before it would change nothing.
func (r *missedRig) answer(observation contracts.CIObservation) []contracts.CIHead {
	r.t.Helper()
	h := head{observation.Owner, observation.Repo, observation.Number, observation.SHA}
	if slices.Contains(bucketKeys(r.t, r.store), h.key()) {
		awaitRowAtStored(r.t, r.store, h)
	}
	observation.Number = ""
	records, err := r.store.RecordHeld(r.t.Context(), observation)
	if err != nil {
		r.t.Fatalf("fold the answer %+v: %v", observation, err)
	}
	var heads []contracts.CIHead
	for _, record := range records {
		if record.Changed {
			heads = append(heads, record.CIHead)
		}
	}
	return heads
}

func (r *missedRig) listing(n int, runs ...contracts.CIObservation) {
	r.t.Helper()
	for _, run := range runs {
		run.RunAttempt = n
		r.answer(run)
	}
}

func (r *missedRig) settle(h head) int {
	r.t.Helper()
	awaitRowAtStored(r.t, r.store, h)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	r.fake.Advance(2 * heldDebounce)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	return r.pub.count()
}

func (r *missedRig) wantHeld(h head, reason heldReason) {
	r.t.Helper()
	r.fake.Advance(heldBound)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	for _, line := range r.heldLines() {
		if line["number"] != h.number || line["sha"] != h.sha {
			continue
		}
		held, _ := line["held"].([]any)
		for _, entry := range held {
			if text, _ := entry.(string); strings.Contains(text, string(reason)) {
				return
			}
		}
	}
	r.t.Fatalf("no held line of %s names %q:\n%s", h.key(), reason, r.logs.String())
}

func (r *missedRig) settled() Summary {
	r.t.Helper()
	var sum Summary
	if err := json.Unmarshal([]byte(r.pub.last().Payload), &sum); err != nil {
		r.t.Fatalf("decode the settlement: %v", err)
	}
	return sum
}

func awaitRowAtStored(t *testing.T, s *Store, h head) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read the record of %s: %v", h.key(), err)
	}
	testwait.Until(t, fmt.Sprintf("the copy to hold %s at revision %d", h.key(), entry.Revision()), func() (uint64, bool) {
		row, held := s.cached(h.key())
		return row.Revision, held && row.Revision == entry.Revision()
	})
}

func missedHead(n int) head {
	return head{"example-org", "example-repo", fmt.Sprint(60 + n), fmt.Sprintf("%040x", 0xa60+n)}
}

func TestSettlementsPreserveContradictorySameNamedWorkflowRuns(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "cancelled"} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reverse=%t", conclusion, reverse), func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(20)
				first := actionsRun(h, "test", 101, "501", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
				first.Conclusion = conclusion
				second := actionsRun(h, "test", 102, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:46:00Z")
				runs := []contracts.CIObservation{first, second}
				if reverse {
					slices.Reverse(runs)
				}
				for _, run := range runs {
					recordRunDelivery(t, r, h, run)
					name, workflowID := "experiment-tests", 701
					if run.CheckRunID == 102 {
						name, workflowID = "grade-tests", 702
					}
					recordWorkflowDelivery(t, r, h, run.SuiteID, name, workflowID, 1)
					r.record(completedSuite(h, run.SuiteID, 1, "2026-11-19T15:50:00Z"))
				}
				if got := r.settle(h); got != 1 {
					t.Fatalf("complete workflows published %d settlements, want 1", got)
				}
				var payload struct {
					Details []struct {
						Name          string `json:"name"`
						ID            uint64 `json:"id"`
						Conclusion    string `json:"conclusion"`
						Disposition   string `json:"disposition"`
						Workflow      string `json:"workflow"`
						WorkflowRunID string `json:"workflow_run_id"`
						URL           string `json:"url"`
					} `json:"check_run_details"`
					Counts map[string]int `json:"run_counts"`
				}
				env := r.pub.last()
				saveEmittedEnvelope(t, env)
				if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
					t.Fatalf("decode published payload: %v", err)
				}
				if len(payload.Details) != 2 {
					t.Fatalf("published %d details, want both runs 101 and 102: %s", len(payload.Details), env.Payload)
				}
				for i, want := range []struct {
					id                               uint64
					conclusion, workflow, workflowID string
				}{{101, conclusion, "experiment-tests", "701"}, {102, "success", "grade-tests", "702"}} {
					got := payload.Details[i]
					if got.ID != want.id || got.Name != "test" || got.Conclusion != want.conclusion ||
						got.Workflow != want.workflow || got.WorkflowRunID != want.workflowID || got.Disposition != "current" ||
						got.URL != fmt.Sprintf("https://example-host/runs/%d", want.id) {
						t.Fatalf("detail %d = %+v, want %+v", i, got, want)
					}
				}
				group := "failed"
				if conclusion == "cancelled" {
					group = "cancelled"
				}
				if payload.Counts["passed"] != 1 || payload.Counts[group] != 1 || payload.Counts["unresolved"] != 0 {
					t.Fatalf("published run counts = %v, want one passed and one %s", payload.Counts, group)
				}
				legacy := r.settled()
				if len(legacy.CheckRuns) != 1 || legacy.CheckRuns[0].ID != 102 || legacy.Passed.Count != 1 {
					t.Fatalf("legacy projection changed: %+v", legacy)
				}
				if conclusion == "failure" && (len(legacy.FailingChecks) != 1 || legacy.FailingChecks[0].URL != first.URL) {
					t.Fatalf("failing checks lost run 101: %+v", legacy.FailingChecks)
				}
				if !strings.Contains(env.PayloadSummary, "1 passed") || !strings.Contains(env.PayloadSummary, "1 "+group) {
					t.Fatalf("published headline lost the contradictory outcomes: %s", env.PayloadSummary)
				}
			})
		}
	}
}

func recordRunDelivery(t *testing.T, r *missedRig, h head, run contracts.CIObservation) {
	t.Helper()
	body := map[string]any{
		"action":     "completed",
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}},
		"check_run": map[string]any{
			"id": run.CheckRunID, "name": run.CheckName, "head_sha": h.sha,
			"status": run.Status, "conclusion": run.Conclusion, "html_url": run.URL,
			"started_at": run.StartedAt, "completed_at": run.CompletedAt,
			"app": map[string]any{"id": 15368}, "check_suite": map[string]any{"id": run.SuiteID},
			"pull_requests": []any{map[string]any{"number": h.number}},
		},
	}
	observations := contracts.GithubCIObservations("check_run", body, "")
	if len(observations) != 1 {
		t.Fatalf("webhook mapped to %d runs, want 1", len(observations))
	}
	r.record(observations...)
}

func recordWorkflowDelivery(t *testing.T, r *missedRig, h head, suite, name string, id, attempt int, started ...string) {
	t.Helper()
	body := map[string]any{
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}},
		"workflow":   map[string]any{"name": name},
		"workflow_run": map[string]any{
			"id": id, "name": name, "check_suite_id": suite, "head_sha": h.sha,
			"event": "pull_request", "path": ".github/workflows/" + name + ".yaml",
			"run_attempt": attempt, "run_started_at": cmp.Or(append(started, "2026-11-19T15:39:00Z")...),
			"pull_requests": []any{map[string]any{"number": h.number}},
		},
	}
	observations := contracts.GithubSuiteEventObservations("workflow_run", body)
	if len(observations) != 1 {
		t.Fatalf("workflow delivery mapped to %d facts, want 1", len(observations))
	}
	if _, err := r.store.RecordSuiteEvent(t.Context(), observations[0]); err != nil {
		t.Fatalf("record workflow delivery: %v", err)
	}
}

func saveEmittedEnvelope(t *testing.T, env contracts.Envelope) {
	t.Helper()
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatalf("encode published envelope: %v", err)
	}
	t.Logf("published envelope: %s", raw)
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		outputs = os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	}
	if outputs == "" {
		return
	}
	path := filepath.Join(outputs, strings.ReplaceAll(t.Name(), "/", "-")+".json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("save published envelope: %v", err)
	}
	t.Logf("published envelope artifact: %s", path)
}

// A head whose check runs all finished settles only once each suite that can hold it is whole: the
// record holds the suite every run names, and a completed suite holds as many check runs of its
// newest attempt as GitHub counted in it (latest_check_runs_count), counting runs the verdict rule
// dropped, an Actions run of the merge bot's name beside the bot's newer run and, past attempt 1,
// only runs placed in that attempt, by a workflow_job delivery or by a listing's repair answer. A
// completion older than the newest attempt's start is held as running, and at an equal second
// counts only where it was folded after that attempt's first fact and no run placed in the attempt
// began or ended after it. Dispatch's repair and backfill answers, folded onto the records the
// store holds, make such a head whole, and a head with no record takes none of them. A listing's
// answer that gives the window's or the bot's displaced run its App, where an earlier answer gave
// it none, takes that run's suite, which no writer records, out of the head's suites. Each row runs
// the summarizer's own pass with verify off on a fake clock.
func TestAHeadWithAMissedDeliveryIsNeverPublishedSettled(t *testing.T) {
	t.Parallel()
	t.Run("a a suite completed short of a run, then the listing's answers", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(1)
		r.record(
			actionsRun(h, "build", 11, "1001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
			actionsRun(h, "lint", 12, "1001", "2026-11-19T15:40:00Z", "2026-11-19T15:46:00Z"),
			completedSuite(h, "1001", 3, "2026-11-19T15:50:00Z"),
		)
		if got := r.settle(h); got != 0 {
			t.Fatalf("a suite counted 3 runs and the record held 2: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteShort)
		r.listing(1,
			actionsRun(h, "build", 11, "1001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
			actionsRun(h, "lint", 12, "1001", "2026-11-19T15:40:00Z", "2026-11-19T15:46:00Z"),
			actionsRun(h, "test", 13, "1001", "2026-11-19T15:40:00Z", "2026-11-19T15:49:00Z"),
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("the listing's answers made the suite whole: %d settlements, want 1", got)
		}
		if runs := r.settled().CheckRuns; len(runs) != 3 {
			t.Fatalf("the settlement names %d runs, want 3: %+v", len(runs), runs)
		}
	})

	t.Run("b a run whose suite's completion is missing, then the suite's answer", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(2)
		r.record(actionsRun(h, "build", 21, "2001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("a run names suite 2001 the record lacks: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteMissing)
		if heads := r.answer(completedSuite(h, "2001", 1, "2026-11-19T15:46:00Z")); len(heads) != 1 {
			t.Fatalf("the suite's answer changed %v, want the one record of its commit", heads)
		}
		if got := r.settle(h); got != 1 {
			t.Fatalf("the suite's answer made the head whole: %d settlements, want 1", got)
		}
	})

	t.Run("c a run whose completion is missing", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(3)
		r.record(
			actionsRun(h, "build", 31, "3001", "2026-11-19T15:40:00Z", ""),
			completedSuite(h, "3001", 1, "2026-11-19T15:46:00Z"),
		)
		if got := r.settle(h); got != 0 {
			t.Fatalf("a run still in progress: %d settlements, want none", got)
		}
	})

	t.Run("d a run the verdict rule dropped counts on its suite", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4)
		if _, err := r.store.NoteDroppedRun(t.Context(), actionsRun(h, "tester", 42, "4001", "2026-11-19T15:40:00Z", "2026-11-19T15:44:00Z")); err != nil {
			t.Fatalf("note the dropped run: %v", err)
		}
		r.record(
			actionsRun(h, "build", 41, "4001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
			completedSuite(h, "4001", 2, "2026-11-19T15:46:00Z"),
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("a suite of 2 runs, one held and one dropped: %d settlements, want 1", got)
		}
		if runs := r.settled().CheckRuns; len(runs) != 1 || runs[0].Name != "build" {
			t.Fatalf("the settlement names %+v, want build alone", runs)
		}
	})

	rerun := func(r *missedRig, h head, suite string) {
		r.attempt(h, suite, 1, "2026-11-19T15:30:00Z")
		r.record(
			actionsRun(h, "a", 100, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"),
			actionsRun(h, "b", 101, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, suite, 2, "2026-11-19T15:37:00Z"),
		)
		r.attempt(h, suite, 2, "2026-11-19T16:00:00Z")
	}
	secondA := func(h head, suite string) contracts.CIObservation {
		return actionsRun(h, "a", 200, suite, "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	}
	secondB := func(h head, suite string) contracts.CIObservation {
		return actionsRun(h, "b", 201, suite, "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z")
	}

	t.Run("e a re-run whose runs are placed in attempt 2 by their jobs", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(5)
		rerun(r, h, "5001")
		r.record(secondA(h, "5001"), secondB(h, "5001"))
		r.job(h, 200, 2)
		r.job(h, 201, 2)
		r.record(completedSuite(h, "5001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "5001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("attempt 2's 2 runs placed: %d settlements, want 1", got)
		}
	})

	t.Run("g a re-run short of a run of attempt 2, though attempt 1 holds its name", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(7)
		rerun(r, h, "7001")
		r.record(secondA(h, "7001"))
		r.job(h, 200, 2)
		r.record(completedSuite(h, "7001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "7001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 0 {
			t.Fatalf("attempt 2 holds 1 of its 2 runs: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteShort)
	})

	t.Run("h suite 136214116973's shape: 10 names, attempt 2 counts 9", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(8)
		const suite = "136214116973"
		r.attempt(h, suite, 1, "2026-11-19T15:30:00Z")
		for i := range 10 {
			r.record(actionsRun(h, fmt.Sprintf("job-%d", i), uint64(1000+i), suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"))
		}
		r.attempt(h, suite, 2, "2026-11-19T16:00:00Z")
		for i := range 9 {
			r.record(actionsRun(h, fmt.Sprintf("job-%d", i), uint64(2000+i), suite, "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
			r.job(h, uint64(2000+i), 2)
		}
		r.record(completedSuite(h, suite, 9, "2026-11-19T16:06:00Z"))
		r.attemptEnds(h, suite, 2, "2026-11-19T16:06:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("attempt 2's 9 runs placed: %d settlements, want 1", got)
		}
	})

	t.Run("i a re-run with no run placed, then the listing of attempt 2", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(9)
		rerun(r, h, "9001")
		r.record(secondA(h, "9001"), secondB(h, "9001"), completedSuite(h, "9001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "9001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 0 {
			t.Fatalf("a re-run with no run placed in attempt 2: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteShort)
		r.listing(2, secondA(h, "9001"), secondB(h, "9001"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("the listing placed attempt 2's runs: %d settlements, want 1", got)
		}
	})

	t.Run("j attempt 1's completion stands while attempt 2's is missing, then the suite's repair answer", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(10)
		const suite = "10001"
		r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
		for i := range 46 {
			r.record(actionsRun(h, fmt.Sprintf("leg-%d", i), uint64(1000+i), suite, "2026-11-19T15:01:00Z", "2026-11-19T15:20:00Z"))
		}
		r.record(completedSuite(h, suite, 46, "2026-11-19T15:30:00Z"))
		r.attempt(h, suite, 2, "2026-11-19T16:00:00Z")
		for i := range 45 {
			r.record(actionsRun(h, fmt.Sprintf("leg-%d", i), uint64(2000+i), suite, "2026-11-19T16:01:00Z", "2026-11-19T16:10:00Z"))
			r.job(h, uint64(2000+i), 2)
		}
		if got := r.settle(h); got != 0 {
			t.Fatalf("attempt 1's completion while attempt 2 runs: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteRunning)
		r.answer(completedSuite(h, suite, 45, "2026-11-19T16:11:00Z"))
		r.attemptEnds(h, suite, 2, "2026-11-19T16:11:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("the suite's repair answer completed attempt 2 with its 45 runs placed: %d settlements, want 1", got)
		}
	})

	t.Run("f a backfill answer of a commit the store holds no record of", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(6)
		if err := r.store.WaitForCacheReady(t.Context()); err != nil {
			t.Fatalf("cache: %v", err)
		}
		if heads := r.answer(actionsRun(h, "build", 61, "6001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")); len(heads) != 0 {
			t.Fatalf("an answer of a commit with no record changed %v, want none", heads)
		}
		r.answer(completedSuite(h, "6001", 1, "2026-11-19T15:46:00Z"))
		if keys := bucketKeys(t, r.store); len(keys) != 0 {
			t.Fatalf("the answers made records %v, want none", keys)
		}
		r.fake.Advance(2 * heldDebounce)
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		if got := r.pub.count(); got != 0 {
			t.Fatalf("%d settlements, want none", got)
		}
	})

	t.Run("k a re-run job's queued delivery before the record, its completed one after", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(11)
		if err := r.store.WaitForCacheReady(t.Context()); err != nil {
			t.Fatalf("cache: %v", err)
		}
		r.job(h, 200, 2)
		r.job(h, 201, 2)
		if keys := bucketKeys(t, r.store); !slices.Equal(keys, []string{pendingJobsKey(h.owner, h.repo, h.sha)}) {
			t.Fatalf("a job's delivery made keys %v, want the commit's pending entry alone and no record", keys)
		}
		rerun(r, h, "11001")
		r.record(secondA(h, "11001"), secondB(h, "11001"))
		r.job(h, 200, 2)
		r.job(h, 201, 2)
		r.record(completedSuite(h, "11001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "11001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("each job's completed delivery came after the record: %d settlements, want 1", got)
		}
	})

	t.Run("l a re-run job all of whose deliveries came before the record is placed by its pending note", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(12)
		if err := r.store.WaitForCacheReady(t.Context()); err != nil {
			t.Fatalf("cache: %v", err)
		}
		r.job(h, 201, 2)
		if keys := bucketKeys(t, r.store); !slices.Equal(keys, []string{pendingJobsKey(h.owner, h.repo, h.sha)}) {
			t.Fatalf("a job's delivery before the record left keys %v, want the commit's pending entry alone", keys)
		}
		rerun(r, h, "12001")
		r.record(secondA(h, "12001"), secondB(h, "12001"))
		r.job(h, 200, 2)
		r.record(completedSuite(h, "12001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "12001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("run 201 placed by the pending note its record took in: %d settlements, want 1", got)
		}
	})

	tie := func(r *missedRig, h head, suite, secondStarted, secondEnded string) {
		r.attempt(h, suite, 1, "2026-11-19T15:30:00Z")
		r.record(
			actionsRun(h, "a", 100, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"),
			actionsRun(h, "b", 101, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, suite, 2, "2026-11-19T16:00:00Z"),
		)
		r.attempt(h, suite, 2, "2026-11-19T16:00:00Z")
		r.record(
			actionsRun(h, "a", 200, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"),
			actionsRun(h, "b", 201, suite, secondStarted, secondEnded),
		)
		r.job(h, 200, 2)
		r.job(h, 201, 2)
		r.attemptEnds(h, suite, 2, max(secondEnded, "2026-11-19T16:00:00Z"))
	}

	t.Run("m a completion at attempt 2's start second", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(13)
		tie(r, h, "13001", "2026-11-19T15:31:00Z", "2026-11-19T15:36:00Z")
		if got := r.settle(h); got != 0 {
			t.Fatalf("a completion at attempt 2's start folded before its first fact: %d settlements, want none", got)
		}
		r.wantHeld(h, heldSuiteRunning)
		r.answer(completedSuite(h, "13001", 2, "2026-11-19T16:00:00Z"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("the same completion folded after attempt 2's first fact: %d settlements, want 1", got)
		}

		r2, h2 := newMissedRig(t), missedHead(14)
		tie(r2, h2, "14001", "2026-11-19T16:00:30Z", "2026-11-19T16:01:00Z")
		if heads := r2.answer(completedSuite(h2, "14001", 2, "2026-11-19T16:00:00Z")); len(heads) != 1 {
			t.Fatalf("the completion folded after attempt 2's first fact changed %v, want the one record of its commit", heads)
		}
		if got := r2.settle(h2); got != 0 {
			t.Fatalf("a run placed in attempt 2 began after the completion: %d settlements, want none", got)
		}
		r2.wantHeld(h2, heldSuiteRunning)
	})

	t.Run("n an Actions merge-bot run counts on its suite beside the bot's newer run", func(t *testing.T) {
		for n, row := range []struct {
			name     string
			botFirst bool
		}{
			{"the bot's run takes the name from the Actions run", false},
			{"the Actions run arrives under the bot's run", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				r, h := newMissedRig(t, WithMergeBotApp(botApp)), missedHead(15+n)
				actions := actionsRun(h, checknames.MergeBotCheck, 200, "15001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
				bot := actionsRun(h, checknames.MergeBotCheck, 300, "", "2026-11-19T15:46:00Z", "2026-11-19T15:46:00Z")
				bot.AppID = botApp
				runs := []contracts.CIObservation{actions, bot}
				if row.botFirst {
					runs = []contracts.CIObservation{bot, actions}
				}
				r.record(runs...)
				r.record(completedSuite(h, "15001", 1, "2026-11-19T15:47:00Z"))
				if got := r.settle(h); got != 1 {
					t.Fatalf("suite 15001 counts 1 run, Actions' merge-bot run 200 beside the bot's run 300: %d settlements, want 1", got)
				}
			})
		}
	})

	t.Run("o the window's or the bot's displaced run answered with no App, then the listing's answer with its App", func(t *testing.T) {
		for n, row := range []struct{ name, app string }{
			{checknames.MergeBotCheck, botApp},
			{checknames.MergeWindowCheck, windowApp},
		} {
			t.Run(row.name, func(t *testing.T) {
				r, h := newMissedRig(t, WithMergeBotApp(botApp), WithMergeWindowApp(windowApp)), missedHead(17+n)
				foreign := actionsRun(h, row.name, 400, "", "2026-11-19T15:41:00Z", "2026-11-19T15:42:00Z")
				foreign.AppID = foreignApp
				r.record(
					actionsRun(h, "build", 1701, "17001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
					completedSuite(h, "17001", 1, "2026-11-19T15:46:00Z"),
					foreign,
				)
				own := actionsRun(h, row.name, 300, "17002", "2026-11-19T15:38:00Z", "2026-11-19T15:39:00Z")
				own.AppID = ""
				r.answer(own)
				if got := r.settle(h); got != 0 {
					t.Fatalf("run 300 with no App names suite 17002, which no writer records: %d settlements, want none", got)
				}
				r.wantHeld(h, heldSuiteMissing)
				own.AppID = row.app
				r.listing(1, own)
				st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if i := slices.IndexFunc(st.Runs[row.name], func(run Check) bool { return run.CheckRunID == 300 }); i < 0 || st.Runs[row.name][i].AppID != row.app {
					t.Fatalf("after the listing's answer the record keeps the other runs %+v of %s, want run 300 of App %s", st.Runs[row.name], row.name, row.app)
				}
				if got := r.settle(h); got != 1 {
					t.Fatalf("the listing's answer gave run 300 its App %s, whose suites hold no head: %d settlements, want 1", row.app, got)
				}
			})
		}
	})
}

// A repair answer moves no quiet period of its own beyond what its run or suite changes, and a job's
// or a dropped run's note that leaves the current runs as they were changes no snapshot: the notes hold
// a head back or let it go.
func TestANoteMovesNoSnapshot(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(20)
	rerunNote(r, h)
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	r.job(h, 200, 2)
	if _, err := r.store.NoteDroppedRun(t.Context(), actionsRun(h, "tester", 202, "20001", "2026-11-19T16:01:00Z", "2026-11-19T16:02:00Z")); err != nil {
		t.Fatalf("note the dropped run: %v", err)
	}
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.JobAttempts[200] != 2 || len(after.DroppedRuns["20001"]) != 1 {
		t.Fatalf("the notes wrote job attempts %v and dropped runs %v, want job 200 in attempt 2 and run 202 dropped", after.JobAttempts, after.DroppedRuns)
	}
	if after.Hash() != before.Hash() || after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
		t.Fatalf("a note moved the snapshot, generation or last event: before %s/%d/%d, after %s/%d/%d",
			before.Hash(), before.Generation, before.LastEventAt, after.Hash(), after.Generation, after.LastEventAt)
	}
}

func rerunNote(r *missedRig, h head) {
	r.attempt(h, "20001", 1, "2026-11-19T15:30:00Z")
	r.record(actionsRun(h, "a", 100, "20001", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"))
	r.attempt(h, "20001", 2, "2026-11-19T16:00:00Z")
}

// A head whose GitHub Actions suite GitHub never completes stays held: its run names a suite the
// record never holds, since GitHub sends a suite's completion alone to every App. The hold lasts
// until the bucket's MaxAge expires the record, and then ends: the copy drops the row, so no pass
// holds, logs or settles the head (the bound the record's lifetime sets). The store's MaxAge is set to a
// millisecond once the head is held, as the expiry sweep sets it from the bucket's status, and the
// store's clock moves past the record's put: the store judges a record's age on its own clock, and
// the bucket stamps the put on the server's.
func TestAHeadWhoseSuiteNeverCompletesIsHeldUntilItsRecordExpires(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(30)
	r.record(actionsRun(h, "build", 3001, "30001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"))
	if got := r.settle(h); got != 0 {
		t.Fatalf("a run names suite 30001, which GitHub never completes: %d settlements, want none", got)
	}
	r.wantHeld(h, heldSuiteMissing)
	r.store.maxAge.Store(1)
	r.fake.Set(time.Now().Add(time.Second))
	testwait.Until(t, "the copy to drop the expired record of "+h.key(), func() (bool, bool) {
		_, held := r.store.cached(h.key())
		return held, !held
	})
	lines := len(r.heldLines())
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if got := r.pub.count(); got != 0 || len(r.heldLines()) != lines {
		t.Fatalf("after the record expired the pass published %d settlements and wrote %d held lines more, want none of either", got, len(r.heldLines())-lines)
	}
}

// When the verdict App is GitHub Actions (WithVerdictApp), the webhook route records none of its
// suites (contracts.VerdictAppsOwnSuite), so the whole-suite rule skips its runs: a head whose
// Actions run names a suite the record lacks settles. With Legion's own verdict App, the same head
// is held as "run's suite missing", as without the option.
func TestTheVerdictAppsRunsNeedNoSuite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		settles bool
		started []string
		seed    int
	}{
		{"GitHub Actions as the verdict App", contracts.GithubActionsAppID, true, nil, 40},
		{"GitHub Actions as the verdict App, beside its workflows' starts", contracts.GithubActionsAppID, true, []string{"40001", "40002"}, 42},
		{"Legion's own verdict App", "77", false, nil, 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC))
			r := &missedRig{heldRig: newHeldRig(t, WithClock(fake), WithVerify(false), WithVerdictApp(tc.verdict)), fake: fake}
			h := missedHead(tc.seed)
			for _, suite := range tc.started {
				r.attempt(h, suite, 1, "2026-11-19T15:39:00Z")
			}
			r.record(actionsRun(h, "ci-ok", uint64(4000+tc.seed), "40001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"))
			got := r.settle(h)
			switch {
			case tc.settles && got != 1:
				t.Fatalf("an Actions run of the verdict App with no suite: %d settlements, want 1", got)
			case !tc.settles && got != 0:
				t.Fatalf("an Actions run whose suite the record lacks, verdict App 77: %d settlements, want none", got)
			case !tc.settles:
				r.wantHeld(h, heldSuiteMissing)
			}
		})
	}
}
