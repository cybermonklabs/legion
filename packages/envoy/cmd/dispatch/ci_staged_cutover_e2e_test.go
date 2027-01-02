//go:build e2e && testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

// GitHub reports a success at the head all along, and the CI record holds it from the activation on.
// The results routes and the merge window count it only while the operator serves the lane. The
// server answers the listener's read requests in every state.
func TestCIServesOnlyBetweenTheOperatorsServeAndLegacy(t *testing.T) {
	s := newBootReadsServer(t, []string{productionGitHubLoopsFile})
	s.env["DISPATCH_PPROF_PORT"] = "0"
	listener := makeCIStateBucket(t, s.natsURL)
	t.Cleanup(listener.StopWatch)
	run := bootReadsRunObject(bootReadsH1, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2,
		s.base, s.base.Add(time.Minute), "success")
	path := bootReadsRepoPath + "/commits/" + bootReadsH1 + "/check-runs"
	listed := map[string]any{"total_count": 1, "check_runs": []any{run}}
	s.github.set(path+"?filter=all&per_page=100", listed)
	s.github.set(path+"?filter=all&page=1&per_page=100", listed)
	pull := bootReadsPulls[0]
	payload := encodedBody(t, map[string]string{
		"kind": "pr", "action": "opened", "repo": bootReadsRepo, "number": strconv.Itoa(pull.number),
		"head_sha": pull.head, "head_repo": bootReadsRepo, "base_ref": "main", "state": "open", "draft": "false",
	})
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), s.database.Pool, []string{bootReadsRepo}, string(payload)); err != nil || !wrote {
		t.Fatalf("record the window's open pull request: wrote=%t, err=%v", wrote, err)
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
	bucket := ciStateBucket(t, s.natsURL)
	answersRead := func(when string) {
		t.Helper()
		request := "read." + cirecord.Key(bootReadsOwner, bootReadsName, strconv.Itoa(pull.number), pull.head)
		if _, err := bucket.Create(request, fmt.Appendf(nil, `{"kind":"read","owner":%q,"repo":%q,"number":"%d","sha":%q}`,
			bootReadsOwner, bootReadsName, pull.number, pull.head)); err != nil {
			t.Fatalf("write the listener's read request %s: %v", when, err)
		}
		testwait.Until(t, "the CI verify to answer the listener's read request "+when, func() (string, bool) {
			_, err := bucket.Get(request)
			return fmt.Sprintf("read of the request: %v", err), errors.Is(err, nats.ErrKeyNotFound)
		})
	}
	wantWindow := func(passed bool) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the merge window to count the check as passed (%t)", passed), func() (string, bool) {
			snapshot, err := delivery.NewAttributor().WithMergeWindow([]string{bootReadsRepo}).LoadEveryWindowSnapshot(t.Context(), s.database.Pool, bootReadsRepo, time.Now())
			if err != nil {
				return err.Error(), false
			}
			for _, pull := range snapshot.PullRequests {
				if pull.Number != bootReadsPulls[0].number {
					continue
				}
				counted := pull.ChecksHead == bootReadsH1 && !slices.Contains(pull.Unread, mergewindow.UnreadChecks) &&
					slices.Contains(pull.SuccessfulChecks, bootReadsNameR2)
				return fmt.Sprintf("checks at %q, unread %v, passed %v", pull.ChecksHead, pull.Unread, pull.SuccessfulChecks), counted == passed
			}
			return "the window has not read the test pull request", false
		})
	}

	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "staged-cutover")
	l := s.lane
	l.awaitApplied(l.publishWhole([]map[string]any{run},
		bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, bootReadsSuiteU, 1, "success", s.base, s.base.Add(time.Minute)),
		bootReadsWorkflowRunObject(bootReadsH1, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", s.base, s.base.Add(time.Minute))))
	wantResults(string(cichecks.CaseReadFailed))
	wantWindow(false)
	answersRead("before the lane serves")
	if out, err := lane("serve", "--generation", "1"); err == nil || !strings.Contains(out, "full backfill") {
		t.Errorf("ci-lane serve before full backfill: %v, %s; want refusal naming the full backfill", err, out)
	}

	if _, err := s.database.Pool.Exec(t.Context(), `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	wantResults(string(cichecks.CaseReadFailed))
	if out, err := lane("serve", "--generation", "1"); err != nil {
		t.Fatalf("ci-lane serve: %v\n%s", err, out)
	}
	wantResults("success")
	wantWindow(true)
	answersRead("while the lane serves")
	if out, err := lane("legacy"); err != nil {
		t.Fatalf("ci-lane legacy: %v\n%s", err, out)
	}
	wantResults(string(cichecks.CaseReadFailed))
	wantWindow(false)
	answersRead("after the serving ended")
	if out, err := lane("serve", "--generation", "1"); err != nil {
		t.Fatalf("ci-lane serve again with no new backfill: %v\n%s", err, out)
	}
	wantResults("success")
	wantWindow(true)
}

func TestKeylessLoginSettlesCurrentHeadsAsTheServingStartsAndEnds(t *testing.T) {
	s := newBootReadsServer(t, nil)
	delete(s.env, "DISPATCH_APP_PEM_B64")
	delete(s.env, "DISPATCH_CANCEL_APP_PEM_B64")
	s.env["DISPATCH_APP_CLIENT_ID"] = "Iv1.keyless-login"
	s.env["DISPATCH_APP_ID"] = "123"
	process := s.start("keyless login")
	bootReadsAwaitBound(t, s.lane.js, s.database.Pool)
	pull := bootReadsPulls[0]
	awaitState := func(when, want string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the published check state %s to be %q", when, want), func() (string, bool) {
			var state string
			if err := s.database.Pool.QueryRow(t.Context(), `select coalesce((
				select state from check_states where issue_key = $1 and repo = $2 and head_sha = $3
				and check_block_id = 'k1' and event_seq > 0), '')`, pull.issue, bootReadsRepo, pull.head).Scan(&state); err != nil {
				t.Fatalf("read the published check state: %v", err)
			}
			return state, state == want
		})
	}

	bootReadsLaneControl(t, s.binary, s.database.Pool, s.databaseURL, s.natsURL, contracts.LaneActivate, 1, "keyless-serving")
	l := s.lane
	l.awaitApplied(l.publishWhole([]map[string]any{bootReadsRunObject(pull.head, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU,
		bootReadsNameR2, s.base, s.base.Add(time.Minute), "success")},
		bootReadsSuiteObject(pull.head, pull.number, bootReadsSuiteU, 1, "success", s.base, s.base.Add(time.Minute)),
		bootReadsWorkflowRunObject(pull.head, bootReadsWorkflowU, bootReadsSuiteU, 1, "success", s.base, s.base.Add(time.Minute))))
	process.call(t, http.MethodPost, "/api/v1/issues/"+pull.issue+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": bootReadsVerification}), http.StatusCreated)
	awaitState("before the lane serves", "unknown")
	if _, err := s.database.Pool.Exec(t.Context(), `update ci_lane_controls set backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatalf("record the completed full backfill fixture: %v", err)
	}
	if err := cievents.SetServing(t.Context(), s.database.Pool, 1, true); err != nil {
		t.Fatalf("serve the lane: %v", err)
	}
	awaitState("while the lane serves", "yes")
	if err := cievents.SetServing(t.Context(), s.database.Pool, 0, false); err != nil {
		t.Fatalf("end the serving: %v", err)
	}
	awaitState("after the serving ended", "unknown")
}
