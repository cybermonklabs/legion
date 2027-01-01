//go:build e2e && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	s.env["DISPATCH_PPROF_PORT"] = "0"
	legacy := makeCIStateBucket(t, s.natsURL)
	t.Cleanup(legacy.StopWatch)
	if err := recordLegacyActionsRun(t.Context(), legacy, strconv.Itoa(bootReadsPulls[0].number), bootReadsH1, s.base); err != nil {
		t.Fatalf("record a successful check in the listener's legacy CI store: %v", err)
	}
	legacyRun := bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base, s.base.Add(time.Minute), "success")
	path := bootReadsRepoPath + "/commits/" + bootReadsH1 + "/check-runs"
	legacyAnswer := map[string]any{"total_count": 1, "check_runs": []any{legacyRun}}
	s.github.set(path+"?filter=all&per_page=100", legacyAnswer)
	s.github.set(path+"?filter=all&page=1&per_page=100", legacyAnswer)
	pull := bootReadsPulls[0]
	payload := encodedBody(t, map[string]string{
		"kind": "pr", "action": "opened", "repo": bootReadsRepo, "number": strconv.Itoa(pull.number),
		"head_sha": pull.head, "head_repo": bootReadsRepo, "base_ref": "main", "state": "open", "draft": "false",
	})
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), s.database.Pool, []string{bootReadsRepo}, string(payload)); err != nil || !wrote {
		t.Fatalf("record the window's open pull request: wrote=%t, err=%v", wrote, err)
	}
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
		out, err := dispatchCommand(t, s.binary, map[string]string{"DATABASE_URL": s.databaseURL, "NATS_URLS": s.natsURL},
			append([]string{"ci-lane"}, args...)...).CombinedOutput()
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
	reconciling := func() []string {
		t.Helper()
		return process.goroutinesIn(t, functionName((*startupState).runCIPolling), functionName(duty.RunLeasedFenced))
	}
	waitPass := func(before int) {
		t.Helper()
		testwait.Until(t, "the legacy CI reconcile to record another pass", func() (string, bool) {
			n := passes()
			return fmt.Sprintf("%d passes, was %d", n, before), n > before
		})
	}
	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	newVerifyWatch := func(before string) (name string) {
		t.Helper()
		const stream = "KV_" + cievidence.BucketName
		if _, err := s.lane.js.StreamInfo(stream); err != nil {
			t.Fatalf("read the legacy CI bucket's stream: %v", err)
		}
		return testwait.Until(t, fmt.Sprintf("a watch of the listener's verify requests other than %q", before), func() (string, bool) {
			consumers, err := envoybustest.ListConsumers(t.Context(), conn, stream)
			if err != nil {
				return err.Error(), false
			}
			for _, info := range consumers {
				if strings.HasSuffix(info.Config.FilterSubject, "."+cievidence.BucketName+".verify.*.*.*.*") && info.Name != before {
					return info.Name, true
				}
			}
			return "no such consumer", false
		})
	}
	wantWindow := func(passed bool) {
		t.Helper()
		testwait.Until(t, "the merge window to read the selected CI source", func() (string, bool) {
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
	waitPass(0)
	legacyWatch := newVerifyWatch("")
	wantWindow(true)
	if len(reconciling()) == 0 {
		t.Fatalf("no goroutine of the server runs the legacy CI reconcile before activation:\n%s", strings.Join(process.goroutines(t), "\n\n"))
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

	if _, err := s.database.Pool.Exec(t.Context(), `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	wantResults("success")
	if out, err := lane("serve", "--generation", "1"); err != nil {
		t.Fatalf("ci-lane serve: %v\n%s", err, out)
	}
	wantResults("failure")
	wantWindow(false)
	servingWatch := newVerifyWatch(legacyWatch)
	before := passes()
	testwait.Until(t, "the server to end its legacy CI reconcile in event-serving mode", func() ([]string, bool) {
		running := reconciling()
		return running, len(running) == 0
	})
	if n := passes(); n != before {
		t.Fatalf("the legacy CI reconcile recorded %d passes, %d of them once the server served events, want none then", n, n-before)
	}
	if out, err := lane("legacy"); err != nil {
		t.Fatalf("ci-lane legacy: %v\n%s", err, out)
	}
	wantResults("success")
	waitPass(before)
	newVerifyWatch(servingWatch)
	wantWindow(true)
}

func TestKeylessLoginSettlesCurrentHeadsWhenTheirLegacyCIExpires(t *testing.T) {
	s := newBootReadsServer(t, nil)
	delete(s.env, "DISPATCH_APP_PEM_B64")
	delete(s.env, "DISPATCH_CANCEL_APP_PEM_B64")
	s.env["DISPATCH_APP_CLIENT_ID"] = "Iv1.keyless-login"
	s.env["DISPATCH_APP_ID"] = "123"
	s.env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	s.env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "2s"

	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	const ttl = 8 * time.Second
	info, err := s.lane.js.StreamInfo("KV_" + cievidence.BucketName)
	if err != nil {
		t.Fatalf("read the legacy CI bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxAge = ttl
	config.Duplicates = min(config.Duplicates, ttl)
	if _, err := s.lane.js.UpdateStream(&config); err != nil {
		t.Fatalf("shorten the legacy CI bucket's MaxAge: %v", err)
	}
	legacy := cirecordtest.OpenStore(t, conn, cirecordtest.WithTTL(ttl), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	bucket := ciStateBucket(t, s.natsURL)
	process := s.start("keyless login")
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	pull := bootReadsPulls[0]
	number := strconv.Itoa(pull.number)
	key := cirecord.Key(bootReadsOwner, bootReadsName, number, pull.head)

	ctx := t.Context()
	record := func(t *testing.T) {
		t.Helper()
		if err := recordLegacyActionsRun(ctx, legacy, number, pull.head, s.base); err != nil {
			t.Fatalf("write the sole legacy CI record: %v", err)
		}
	}
	readState := func(t *testing.T) string {
		t.Helper()
		var state string
		if err := s.database.Pool.QueryRow(ctx, `select coalesce((
			select state from check_states where issue_key = $1 and repo = $2 and head_sha = $3
			and check_block_id = 'k1' and event_seq > 0), '')`, pull.issue, bootReadsRepo, pull.head).Scan(&state); err != nil {
			t.Fatalf("read the published check state: %v", err)
		}
		return state
	}
	awaitState := func(t *testing.T, want string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the published check state to be %q", want), func() (string, bool) {
			state := readState(t)
			return state, state == want
		})
	}
	awaitExpiry := func(t *testing.T) {
		t.Helper()
		if _, err := bucket.Get(key); err != nil {
			t.Fatalf("the sole legacy record was not readable before expiry: %v", err)
		}
		testwait.Until(t, "JetStream to expire the sole legacy CI record", func() (error, bool) {
			_, err := bucket.Get(key)
			return err, errors.Is(err, nats.ErrKeyNotFound)
		})
	}

	t.Run("before serve", func(t *testing.T) {
		record(t)
		process.call(t, http.MethodPost, "/api/v1/issues/"+pull.issue+"/artifacts",
			encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
		awaitState(t, "yes")
		awaitExpiry(t)
		awaitState(t, "unknown")
	})

	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "keyless-expiry")
	l := s.lane
	l.awaitApplied(l.publishWhole([]map[string]any{bootReadsRunObject(pull.head, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU,
		bootReadsNameR2, s.base, s.base.Add(time.Minute), "failure")},
		bootReadsSuiteObject(pull.head, pull.number, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute)),
		bootReadsWorkflowRunObject(pull.head, bootReadsWorkflowU, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute))))
	if _, err := s.database.Pool.Exec(ctx, `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	record(t)
	if err := cievents.SetServing(ctx, s.database.Pool, 1, true); err != nil {
		t.Fatalf("enable event serving: %v", err)
	}
	t.Run("event serving", func(t *testing.T) {
		awaitState(t, "no")
		awaitExpiry(t)
		if got := readState(t); got != "no" {
			t.Fatalf("published check state after the legacy record expired = %q, want the event-derived failure", got)
		}
	})

	record(t)
	if err := cievents.SetServing(ctx, s.database.Pool, 0, false); err != nil {
		t.Fatalf("roll back to legacy serving: %v", err)
	}
	t.Run("after rollback", func(t *testing.T) {
		awaitState(t, "yes")
		awaitExpiry(t)
		awaitState(t, "unknown")
	})

	var reconciled int
	if err := s.database.Pool.QueryRow(ctx, `select count(*) from ci_reconcile_passes`).Scan(&reconciled); err != nil || reconciled != 0 {
		t.Fatalf("CI reconcile on keyless login: %d passes, %v; want no passes", reconciled, err)
	}
}

func TestKeylessLoginSettlesConflictingEventCIAndLegacyFailureOnRollback(t *testing.T) {
	s := newBootReadsServer(t, nil)
	delete(s.env, "DISPATCH_APP_PEM_B64")
	delete(s.env, "DISPATCH_CANCEL_APP_PEM_B64")
	s.env["DISPATCH_APP_CLIENT_ID"] = "Iv1.keyless-login"
	s.env["DISPATCH_APP_ID"] = "123"
	s.env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	s.env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "2s"

	conn := testnats.Connect(t, s.natsURL)
	t.Cleanup(conn.Close)
	const ttl = 4 * time.Second
	info, err := s.lane.js.StreamInfo("KV_" + cievidence.BucketName)
	if err != nil {
		t.Fatalf("read the legacy CI bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxAge = ttl
	config.Duplicates = min(config.Duplicates, ttl)
	if _, err := s.lane.js.UpdateStream(&config); err != nil {
		t.Fatalf("shorten the legacy CI bucket's MaxAge: %v", err)
	}
	legacy := cirecordtest.OpenStore(t, conn, cirecordtest.WithTTL(ttl), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	bucket := ciStateBucket(t, s.natsURL)
	process := s.start("keyless login")
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	pull := bootReadsPulls[0]
	number := strconv.Itoa(pull.number)
	key := cirecord.Key(bootReadsOwner, bootReadsName, number, pull.head)

	ctx := t.Context()
	var written time.Time
	record := func(t *testing.T, conclusion string) {
		t.Helper()
		written = time.Now()
		if err := recordCutoverLegacyActionsRun(ctx, legacy, number, pull.head, conclusion, s.base); err != nil {
			t.Fatalf("write the sole legacy CI record: %v", err)
		}
	}
	type publishedCheck struct {
		state, ciCase string
		seq           int64
	}
	readState := func(t *testing.T) publishedCheck {
		t.Helper()
		var got publishedCheck
		err := s.database.Pool.QueryRow(ctx, `select state, ci_case, event_seq from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1' and event_seq > 0`,
			pull.issue, bootReadsRepo, pull.head).Scan(&got.state, &got.ciCase, &got.seq)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the published check state: %v", err)
		}
		return got
	}
	awaitState := func(t *testing.T, want string) publishedCheck {
		t.Helper()
		got := testwait.Until(t, fmt.Sprintf("the published check state to be %q", want), func() (publishedCheck, bool) {
			state := readState(t)
			return state, state.state == want
		})
		t.Logf("published check state %q (CI case %q, event %d) %s after the legacy record was written, which expires after %s",
			got.state, got.ciCase, got.seq, time.Since(written).Round(time.Millisecond), ttl)
		return got
	}
	awaitExpiry := func(t *testing.T) {
		t.Helper()
		if _, err := bucket.Get(key); err != nil {
			t.Fatalf("the sole legacy record was not readable before expiry: %v", err)
		}
		testwait.Until(t, "JetStream to expire the sole legacy CI record", func() (error, bool) {
			_, err := bucket.Get(key)
			return err, errors.Is(err, nats.ErrKeyNotFound)
		})
	}

	t.Run("before serve", func(t *testing.T) {
		record(t, "success")
		process.call(t, http.MethodPost, "/api/v1/issues/"+pull.issue+"/artifacts",
			encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
		awaitState(t, "yes")
		awaitExpiry(t)
		awaitState(t, "unknown")
	})

	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "keyless-expiry")
	l := s.lane
	l.awaitApplied(l.publishWhole([]map[string]any{bootReadsRunObject(pull.head, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU,
		bootReadsNameR2, s.base, s.base.Add(time.Minute), "failure")},
		bootReadsSuiteObject(pull.head, pull.number, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute)),
		bootReadsWorkflowRunObject(pull.head, bootReadsWorkflowU, bootReadsSuiteU, 1, "failure", s.base, s.base.Add(time.Minute))))
	if _, err := s.database.Pool.Exec(ctx, `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	record(t, "success")
	if err := cievents.SetServing(ctx, s.database.Pool, 1, true); err != nil {
		t.Fatalf("enable event serving: %v", err)
	}
	if !t.Run("event serving", func(t *testing.T) {
		awaitState(t, "no")
		awaitExpiry(t)
		before := readState(t)
		if before.state != "no" || before.ciCase != "failure" {
			t.Fatalf("published check after legacy expiry = %+v, want the event-derived failure", before)
		}
		publishedAt := time.Now()
		later := s.base.Add(2 * time.Minute)
		l.awaitApplied(l.publishWhole([]map[string]any{bootReadsRunObject(pull.head, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU,
			bootReadsNameR2, s.base, later, "success")},
			bootReadsSuiteObject(pull.head, pull.number, bootReadsSuiteU, 1, "success", s.base, later),
			bootReadsWorkflowRunObject(pull.head, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", s.base, later)))
		after := awaitState(t, "unknown")
		if after.ciCase != "read_failed" {
			t.Fatalf("published CI case after the conflicting completion = %q, want read_failed", after.ciCase)
		}
		if after.seq <= before.seq {
			t.Fatalf("published event after the conflicting completion = %d, want newer than %d", after.seq, before.seq)
		}
		t.Logf("settled the conflicting completion %s after publishing it", time.Since(publishedAt).Round(time.Millisecond))
	}) {
		return
	}
	t.Run("after rollback", func(t *testing.T) {
		before := readState(t)
		record(t, "failure")
		if err := cievents.SetServing(ctx, s.database.Pool, 0, false); err != nil {
			t.Fatalf("roll back to legacy serving: %v", err)
		}
		failed := awaitState(t, "no")
		if failed.seq <= before.seq {
			t.Fatalf("published event after rollback = %d, want newer than %d", failed.seq, before.seq)
		}
		awaitExpiry(t)
		expired := awaitState(t, "unknown")
		if expired.seq <= failed.seq {
			t.Fatalf("published event after legacy expiry on rollback = %d, want newer than %d", expired.seq, failed.seq)
		}
	})

	var reconciled int
	if err := s.database.Pool.QueryRow(ctx, `select count(*) from ci_reconcile_passes`).Scan(&reconciled); err != nil || reconciled != 0 {
		t.Fatalf("CI reconcile on keyless login: %d passes, %v; want no passes", reconciled, err)
	}
}

func recordCutoverLegacyActionsRun(ctx context.Context, legacy *cirecordtest.Store, number, head, conclusion string, started time.Time) error {
	suite := strconv.FormatInt(bootReadsSuiteU, 10)
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := legacy.RecordSuiteEvent(ctx, contracts.SuiteEventObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, SuiteID: suite, Event: "pull_request",
		Path: ".github/workflows/ci.yaml", RunID: strconv.FormatInt(bootReadsWorkflowU, 10), Attempt: 1,
		RunStartedAt: started.Add(-time.Second).Format(time.RFC3339),
	}); err != nil {
		return err
	}
	if _, err := legacy.Record(ctx, contracts.CIObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, AppID: contracts.GithubActionsAppID,
		CheckName: bootReadsNameR2, CheckRunID: uint64(bootReadsRunR2), SuiteID: suite, Status: "completed", Conclusion: conclusion,
		ObservedAt: observed, StartedAt: started.Format(time.RFC3339), CompletedAt: started.Add(time.Minute).Format(time.RFC3339), RunAttempt: 1,
	}); err != nil {
		return err
	}
	_, err := legacy.Record(ctx, contracts.CIObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, AppID: contracts.GithubActionsAppID,
		SuiteID: suite, Status: "completed", Conclusion: conclusion, ObservedAt: observed, SuiteLatestRuns: 1,
	})
	return err
}
