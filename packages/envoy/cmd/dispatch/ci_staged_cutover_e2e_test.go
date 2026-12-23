//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// GitHub reports a success and the lane reports a failure for the same check and head. The
// sources must disagree so reading the wrong source cannot pass the test.
func TestCIStagedCutoverKeepsLegacyUntilOperatorFlipsAndOnRollback(t *testing.T) {
	s := newBootReadsServer(t, []string{productionGitHubLoopsFile})
	s.env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	s.env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "2s"
	legacy := makeCIStateBucket(t, s.natsURL)
	t.Cleanup(legacy.StopWatch)
	if err := legacy.Record(t.Context(), contracts.CIObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: strconv.Itoa(bootReadsPulls[0].number), SHA: bootReadsH1,
		CheckName: bootReadsNameR2, CheckRunID: uint64(bootReadsRunR2), Status: "completed", Conclusion: "success",
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("record a successful check in the listener's legacy CI store: %v", err)
	}
	legacyRun := bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base, s.base.Add(time.Minute), "success")
	path := bootReadsRepoPath + "/commits/" + bootReadsH1 + "/check-runs"
	legacyAnswer := map[string]any{"total_count": 1, "check_runs": []any{legacyRun}}
	s.github.set(path+"?filter=all&per_page=100", legacyAnswer)
	s.github.set(path+"?filter=all&page=1&per_page=100", legacyAnswer)
	// A canonical head row alone does not tell the window that a pull request is open.
	// Feed the same facts a pull-request delivery gives it before starting the leased passes.
	pull := bootReadsPulls[0]
	payload := encodedBody(t, map[string]string{
		"kind": "pr", "action": "opened", "repo": bootReadsRepo, "number": strconv.Itoa(pull.number),
		"head_sha": pull.head, "head_repo": bootReadsRepo, "base_ref": "main", "state": "open", "draft": "false",
	})
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), s.database.Pool, []string{bootReadsRepo}, string(payload)); err != nil || !wrote {
		t.Fatalf("record the window's open pull request: wrote=%t, err=%v", wrote, err)
	}
	// Exercise the legacy settlement writer explicitly: the fixture's fake GitHub window
	// pass does not schedule a check read for this pull request.
	settlement := encodedBody(t, map[string]any{
		"kind": "checks", "repo": bootReadsRepo, "number": strconv.Itoa(pull.number), "sha": pull.head,
		"check_runs": []map[string]any{{"name": bootReadsNameR2, "id": bootReadsRunR2, "conclusion": "success"}},
	})
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), s.database.Pool, []string{bootReadsRepo}, settlement); err != nil || !wrote {
		t.Fatalf("record the window's legacy CI settlement: wrote=%t, err=%v", wrote, err)
	}
	process := s.start("staged CI")
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	key := bootReadsPulls[0].issue
	process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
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
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	wantVerify := func(want bool) {
		t.Helper()
		const stream = "KV_" + bus.CIStateBucket
		if _, err := s.lane.js.StreamInfo(stream); err != nil {
			t.Fatalf("read the legacy CI bucket's stream: %v", err)
		}
		bootReadsAwait(t, "the legacy verify-request watch to match the serving mode", func() (string, bool) {
			consumers, err := bus.ListConsumers(t.Context(), conn, stream)
			if err != nil {
				return err.Error(), false
			}
			found := false
			for _, info := range consumers {
				found = found || strings.HasSuffix(info.Config.FilterSubject, "."+bus.CIStateBucket+".verify.*.*.*.*")
			}
			return fmt.Sprintf("verify-request consumer present=%t, want %t", found, want), found == want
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
				if pull.ChecksHead != bootReadsH1 || slices.Contains(pull.Unread, mergewindow.UnreadChecks) {
					return fmt.Sprintf("checks at %q unread=%v", pull.ChecksHead, pull.Unread), false
				}
				failed := slices.Contains(pull.FailedChecks, bootReadsNameR2)
				return fmt.Sprintf("required check %q unsuccessful=%t failed=%t, want passed=%t", check, unsuccessful, failed, passed),
					unsuccessful != passed && failed != passed
			}
			return "the window has not read the test pull request", false
		})
	}

	wantResults("success")
	if !testwait.Holds(6*time.Second, testwait.Poll, func() bool { return passes() > 0 }) {
		t.Error("the legacy CI reconcile has not recorded a pass before activation")
	} else {
		wantVerify(true)
		wantWindow(true)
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
	wantVerify(false)
	before := passes()
	if testwait.Holds(6*time.Second, testwait.Poll, func() bool { return passes() > before }) {
		t.Errorf("legacy reconcile recorded a pass in event-serving mode")
	}
	if out, err := lane("legacy"); err != nil {
		t.Fatalf("ci-lane legacy: %v\n%s", err, out)
	}
	wantResults("success")
	waitPass(before)
	wantVerify(true)
	wantWindow(true)
}
