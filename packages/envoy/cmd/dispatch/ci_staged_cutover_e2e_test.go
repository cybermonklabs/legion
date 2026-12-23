//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

// GitHub reports a success and the lane reports a failure for the same check and head. The
// sources must disagree so reading the wrong source cannot pass the test.
func TestCIStagedCutoverKeepsLegacyUntilOperatorFlipsAndOnRollback(t *testing.T) {
	s := newBootReadsServer(t, []string{productionGitHubLoopsFile})
	s.env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	s.env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "2s"
	process := s.start("staged CI")
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	key := bootReadsPulls[0].issue
	process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	legacyRun := bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base, s.base.Add(time.Minute), "success")
	path := bootReadsRepoPath + "/commits/" + bootReadsH1 + "/check-runs"
	legacyAnswer := map[string]any{"total_count": 1, "check_runs": []any{legacyRun}}
	s.github.set(path+"?filter=all&per_page=100", legacyAnswer)
	s.github.set(path+"?filter=all&page=1&per_page=100", legacyAnswer)
	wantResults := func(conclusion string) {
		t.Helper()
		for _, route := range []struct{ path, list string }{
			{"/api/v1/issues/" + key + "/results", "checks"},
			{"/api/v2/issues/" + key + "/checks", "items"},
		} {
			body := process.call(t, http.MethodGet, route.path, "", http.StatusOK)
			answer := eventFedCheckIn(t, string(body), route.list, "k1").CI
			if answer == nil || answer.Commit != bootReadsH1 || answer.Case != conclusion {
				t.Errorf("GET %s: CI %+v; want %s at %s", route.path, answer, conclusion, bootReadsH1)
			}
		}
	}
	lane := func(args ...string) (string, error) {
		t.Helper()
		home := t.TempDir()
		cmd := exec.CommandContext(testwait.Context(t), s.binary, append([]string{"ci-lane"}, args...)...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + s.databaseURL, "NATS_URLS=" + s.natsURL}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	passes := func() int {
		t.Helper()
		var n int
		if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from ci_reconcile_passes`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitPass := func(before int) {
		t.Helper()
		bootReadsAwait(t, "the legacy CI reconcile to record another pass", func() (string, bool) {
			n := passes()
			return fmt.Sprintf("%d passes, was %d", n, before), n > before
		})
	}
	wantWindow := func(passed bool) {
		t.Helper()
		bootReadsAwait(t, "the merge window to read the selected CI source", func() (string, bool) {
			snapshot, err := delivery.NewAttributor().WithMergeWindow([]string{bootReadsRepo}).LoadEveryWindowSnapshot(t.Context(), s.database.Pool, bootReadsRepo, time.Now())
			if err != nil {
				return err.Error(), false
			}
			for _, pull := range snapshot.PullRequests {
				if pull.Number != bootReadsPulls[0].number {
					continue
				}
				check, unsuccessful := mergewindow.FirstUnsuccessfulCheck(pull, []string{bootReadsNameR2}, nil)
				return fmt.Sprintf("required check %q unsuccessful=%t, want passed=%t", check, unsuccessful, passed), unsuccessful != passed
			}
			return "the window has not read the test pull request", false
		})
	}

	wantResults("success")
	if n := passes(); n == 0 {
		t.Error("the legacy CI reconcile has not recorded a pass before activation")
	}
	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "staged-cutover")
	l := s.lane
	l.awaitApplied(l.publishWhole([]map[string]any{bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU,
		bootReadsNameR2, s.base, s.base.Add(time.Minute), "failure")},
		bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute)),
		bootReadsWorkflowRunObject(bootReadsH1, bootReadsWorkflowU, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute))))
	wantResults("success")
	if out, err := lane("serve", "--generation", "1"); err == nil || !strings.Contains(out, "full backfill") {
		t.Errorf("ci-lane serve before full backfill: %v, %s; want refusal naming the full backfill", err, out)
	}

	// The separate backfill test exercises the producer. Seed its completion here to isolate
	// selection and rollback from the paced run's ten-minute wait.
	if _, err := s.database.Pool.Exec(t.Context(), `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	wantResults("success")
	if out, err := lane("serve", "--generation", "1"); err != nil {
		t.Fatalf("ci-lane serve: %v\n%s", err, out)
	}
	wantResults("failure")
	wantWindow(false)
	before := passes()
	if testwait.Holds(6*time.Second, testwait.Poll, func() bool { return passes() > before }) {
		t.Errorf("legacy reconcile recorded a pass in event-serving mode")
	}
	if out, err := lane("legacy"); err != nil {
		t.Fatalf("ci-lane legacy: %v\n%s", err, out)
	}
	wantResults("success")
	waitPass(before)
	wantWindow(true)
}
