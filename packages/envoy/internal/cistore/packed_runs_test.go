package cistore

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const packWorkflow = ".github/workflows/platform-checks.yml"

var packJobs = []string{"plan", "build", "test", "lint", "package", "report"}

func packSuiteID(i int) string { return strconv.Itoa(70000 + i) }

func packRunID(i, j int) uint64 { return uint64(1_000_000 + i*len(packJobs) + j) }

func packAt(i, minutes int) string {
	return time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC).Add(time.Duration(i*10+minutes) * time.Minute).Format(time.RFC3339)
}

func packURL(h head, i, j, pad int) string {
	return fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d?%s", h.owner, h.repo, 90000+i, packRunID(i, j), strings.Repeat("x", pad))
}

func packSuite(h head, i int) ([]contracts.CIObservation, contracts.SuiteEventObservation, contracts.CIObservation) {
	var runs []contracts.CIObservation
	for j, name := range packJobs {
		runs = append(runs, contracts.CIObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			CheckName: name, CheckRunID: packRunID(i, j), AppID: contracts.GithubActionsAppID, SuiteID: packSuiteID(i),
			URL: packURL(h, i, j, 1400), Status: "completed", Conclusion: "success",
			StartedAt: packAt(i, 1), CompletedAt: packAt(i, 2), ObservedAt: packAt(i, 2),
		})
	}
	return runs, contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: packSuiteID(i), Event: "workflow_dispatch", Path: packWorkflow, RunID: strconv.Itoa(90000 + i),
		Attempt: 1, RunStartedAt: packAt(i, 0),
	}, contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: packSuiteID(i), AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: packAt(i, 3), SuiteLatestRuns: len(packJobs),
	}
}

func recordPackSuite(t *testing.T, s *Store, h head, workflowRuns ...int) {
	t.Helper()
	if _, err := s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", s.marked(byWebhook, func(st *State) bool {
		for _, i := range workflowRuns {
			runs, event, suite := packSuite(h, i)
			for _, run := range runs {
				s.applyCheckRun(st, run)
			}
			applySuiteEvent(st, event)
			s.applySuite(st, suite)
		}
		return true
	})); err != nil {
		t.Fatalf("record workflow runs %v: %v", workflowRuns, err)
	}
}

func recordAtOnce(t *testing.T, s *Store, h head, runs []contracts.CIObservation) {
	t.Helper()
	if _, err := s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", s.marked(byWebhook, func(st *State) bool {
		for _, run := range runs {
			s.applyCheckRun(st, run)
		}
		return true
	})); err != nil {
		t.Fatalf("record %d runs at once: %v", len(runs), err)
	}
}

func storedWire(t *testing.T, s *Store, h head) map[string]any {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	return wire
}

func wantStoredPacked(t *testing.T, s *Store, h head, packed bool) {
	t.Helper()
	wire := storedWire(t, s, h)
	_, isPacked := wire["packed_runs"]
	_, isPlain := wire["runs"]
	if isPacked != packed || isPlain == packed || (packed && wire["runs_whole"] == true) {
		t.Fatalf("the stored record holds a packed run list %t, a plain one %t and says runs_whole %v; want packed %t, and no whole list claimed beside a packed one",
			isPacked, isPlain, wire["runs_whole"], packed)
	}
	if _, marked := getState(t, s, h.owner, h.repo, h.number, h.sha).Suites[packedSuiteID]; marked {
		t.Fatal("a read of a packed record gives the suite that holds it for earlier builds")
	}
}

func plainLen(t *testing.T, st State) int {
	t.Helper()
	type plainState State
	st.Schema = recordSchema
	raw, err := json.Marshal(plainState(st))
	if err != nil {
		t.Fatalf("encode the record plain: %v", err)
	}
	return len(raw)
}

func recordLen(t *testing.T, s *Store, h head) int {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	return len(entry.Value())
}

func checkRunBody(t *testing.T, h head, name string, id uint64, app, suite int, url, at string) []byte {
	t.Helper()
	number, err := strconv.Atoi(h.number)
	if err != nil {
		t.Fatalf("pull request number %q: %v", h.number, err)
	}
	run := map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": "success",
		"started_at": at, "completed_at": at, "head_sha": h.sha, "html_url": url,
		"app":           map[string]any{"id": app},
		"pull_requests": []any{map[string]any{"number": number}},
	}
	if suite != 0 {
		run["check_suite"] = map[string]any{"id": suite}
	}
	body, err := json.Marshal(map[string]any{
		"action":     "completed",
		"check_run":  run,
		"repository": map[string]any{"name": h.repo, "owner": map[string]any{"login": h.owner}, "full_name": h.owner + "/" + h.repo},
	})
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	return body
}

func deliveryMutation(t *testing.T, s *Store, body []byte) func(*State) bool {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode the delivery: %v", err)
	}
	observations := contracts.GithubCIObservations("check_run", payload, "")
	if len(observations) != 1 {
		t.Fatalf("the delivery maps to %d observations, want one", len(observations))
	}
	o := observations[0]
	return identified(o.Repository, s.marked(byWebhook, func(st *State) bool { applied, _ := s.applyCheckRun(st, o); return applied }))
}

func sealedLen(t *testing.T, s *Store, h head, mutate func(*State) bool) int {
	t.Helper()
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	hash, generation := st.Hash(), st.Generation
	if !mutate(&st) {
		t.Fatal("the delivery changes nothing in the record")
	}
	if st.Hash() != hash {
		st.SettledHash = ""
		if st.Generation == generation {
			bumpGeneration(&st)
		}
	}
	return plainLen(t, st)
}

func postCheckRun(t *testing.T, s *Store, body []byte) int {
	t.Helper()
	const secret = "s"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "d-pack-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rr := httptest.NewRecorder()
	GitHubRoute(secret, &heldRoutePublisher{}, s).ServeHTTP(rr, req)
	return rr.Code
}

// A head whose workflow is dispatched again and again holds every run of each job in its record
// (State.Runs). The check_run delivery that takes the record one byte past its bound is stored: the
// record packs its run list, still gives back every run, and the head still settles.
func TestADeliveryThatTakesALargeHeadsRecordOneBytePastItsBoundIsStored(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "223", heldCommit}

	suites := 0
	for ; suites == 0 || recordLen(t, s, h) < maxRecordBytes-32<<10; suites++ {
		recordPackSuite(t, s, h, suites)
	}
	if suites < 3 {
		t.Fatalf("the record reached its fill after %d workflow runs, want at least three so two are superseded", suites)
	}

	final := func(pad int) []byte {
		return checkRunBody(t, h, packJobs[0], packRunID(suites, 0), 15368, 70000+suites, packURL(h, suites, 0, pad), packAt(suites, 2))
	}
	need := func() int { return maxRecordBytes + 1 - sealedLen(t, s, h, deliveryMutation(t, s, final(0))) }
	padName := func(p int) string { return fmt.Sprintf("deploy-%02d", p) }
	pads := 0
	for gap := need(); gap > 1500; gap = need() {
		if _, err := s.Record(t.Context(), contracts.CIObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			CheckName: padName(pads), CheckRunID: uint64(5_000_000 + pads), AppID: "4242",
			URL:    fmt.Sprintf("https://example-host/deploys/%d?%s", pads, strings.Repeat("y", min(1500, max(0, gap-1200)))),
			Status: "completed", Conclusion: "success", ObservedAt: packAt(suites, 1),
		}); err != nil {
			t.Fatalf("record pad %d: %v", pads, err)
		}
		pads++
	}
	k := need()
	if k < 0 {
		t.Fatalf("the record is %d bytes past where the final delivery would take it to its bound plus one", -k)
	}
	body := final(k)
	if size := sealedLen(t, s, h, deliveryMutation(t, s, body)); size != maxRecordBytes+1 {
		t.Fatalf("the final delivery takes the record to %d bytes, want %d, its bound plus one", size, maxRecordBytes+1)
	}

	if code := postCheckRun(t, s, body); code != http.StatusOK {
		t.Fatalf("the delivery that takes the record to its bound plus one byte was answered %d, want 200", code)
	}
	if size := recordLen(t, s, h); size > maxRecordBytes {
		t.Fatalf("the stored record is %d bytes, past its %d-byte bound", size, maxRecordBytes)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if st.Overflowed {
		t.Fatal("the record is marked overflowed")
	}
	if got := st.Checks[packJobs[0]].CheckRunID; got != checkRunID(packRunID(suites, 0)) {
		t.Fatalf("the record's %s check is run %d, want the delivered run %d", packJobs[0], got, packRunID(suites, 0))
	}
	wantStoredPacked(t, s, h, true)
	held := map[string]int{}
	for run := range st.eachRun() {
		held[run.SuiteID]++
	}
	for i := range suites {
		id := packSuiteID(i)
		if held[id] != len(packJobs) || !st.SuiteFacts[id].Known() {
			t.Fatalf("suite %s holds %d runs with facts %+v, want all %d of its runs and its facts", id, held[id], st.SuiteFacts[id], len(packJobs))
		}
	}
	if newest := packSuiteID(suites); held[newest] != 1 || !st.RunsWhole {
		t.Fatalf("the delivered run's suite %s holds %d runs and the list is whole %t, want the delivered run and a whole list", newest, held[newest], st.RunsWhole)
	}
	for p := range pads {
		if _, kept := st.Checks[padName(p)]; !kept {
			t.Fatalf("the record dropped check %s, which no later run superseded", padName(p))
		}
	}

	newest := packSuiteID(suites)
	if _, err := s.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: newest, Event: "workflow_dispatch", Path: packWorkflow, RunID: strconv.Itoa(90000 + suites),
		Attempt: 1, RunStartedAt: packAt(suites, 0),
	}); err != nil {
		t.Fatalf("record the newest suite's facts: %v", err)
	}
	if _, err := s.RecordSuite(t.Context(), contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: newest, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: packAt(suites, 3), SuiteLatestRuns: 1,
	}); err != nil {
		t.Fatalf("record the newest suite's completion: %v", err)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !SettlementReady(st) {
		t.Fatalf("the packed record is not ready to settle: gaps %+v", gapsOf(st, suiteRuns(st, "")))
	}
}

// A record that holds one run of each check has no run list to pack. The delivery that would take it
// past its bound is answered 200, as no redelivery of it could fit either: the record
// keeps the mark that it is overflowed, which Dispatch reads, and leaves the run out.
func TestADeliveryPastTheBoundOfARecordWithNoRunListIsAnsweredAndMarksItOverflowed(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "224", heldCommit}

	if err := recordBigCheck(s, h, 0); err != nil {
		t.Fatalf("seed the CI record: %v", err)
	}
	next := fillChecks(t, s, h, 1, 0)
	body := checkRunBody(t, h, bigCheckName(next), uint64(1000+next), 4242, 0,
		fmt.Sprintf("https://github.com/%s/%s/runs/%d", h.owner, h.repo, 1000+next), "2026-11-17T05:00:00Z")
	if size := sealedLen(t, s, h, deliveryMutation(t, s, body)); size <= maxRecordBytes {
		t.Fatalf("the delivery takes the record to %d bytes, want past its %d-byte bound", size, maxRecordBytes)
	}

	if code := postCheckRun(t, s, body); code != http.StatusOK {
		t.Fatalf("the delivery past the bound of a record with no run list was answered %d, want 200", code)
	}
	if size := recordLen(t, s, h); size > maxRecordBytes {
		t.Fatalf("overflowed record is %d bytes, past its %d-byte bound", size, maxRecordBytes)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !st.Overflowed {
		t.Fatal("the record is not marked overflowed")
	}
	if _, held := st.Checks[bigCheckName(next)]; held {
		t.Fatal("the record holds the run past its bound")
	}
}

func TestMergingSameTimeCompletionsKeepsTheLaterAttempt(t *testing.T) {
	const id = "10"
	before := Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: packAt(0, 2), LatestRuns: 3, CompletedAttempt: 1}
	after := before
	after.LatestRuns, after.CompletedAttempt = 2, 2
	merged := MergeStates(State{Suites: map[string]Suite{id: before}}, State{Suites: map[string]Suite{id: after}})
	if got := merged.Suites[id]; got != after {
		t.Fatalf("merged same-time completions into %+v, want %+v", got, after)
	}
}

func TestMergingTheSameCompletionKeepsTheHigherRunCount(t *testing.T) {
	t.Parallel()
	const id = "10"
	listed := Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: "2026-11-19T15:02:00Z", LatestRuns: 2, CompletedAttempt: 1, NoPullRequest: true}
	corrected := listed
	corrected.LatestRuns, corrected.NoPullRequest = 3, false
	unknown := listed
	unknown.LatestRuns = 0
	a, b, c := State{Suites: map[string]Suite{id: listed}}, State{Suites: map[string]Suite{id: corrected}}, State{Suites: map[string]Suite{id: unknown}}
	for _, states := range [][]State{{a, b, c}, {b, a, c}, {c, b, a}, {c, a, b}} {
		if got := MergeStates(states...).Suites[id]; got != corrected {
			t.Fatalf("merged one completion's counts 2, 3 and none into %+v, want the higher count: %+v", got, corrected)
		}
	}
}

func TestTheLastFormOfAnOverflowedRecordFitsForAnyHeadAKeyCanName(t *testing.T) {
	t.Parallel()
	const longestSubject = 4096
	name, long := strings.Repeat("<", longestSubject), strings.Repeat("x", maxOverflowedBytes)
	st := State{Owner: name, Repo: name, Number: name, SHA: name, RepositoryID: long, RepositoryNodeID: long,
		Checks: map[string]Check{"test": {CheckRunID: 1, URL: long}}, LastEventAt: math.MinInt64, Generation: math.MaxUint64,
		EmittedCount: math.MaxUint64, SettledEmitted: true, Webhook: true, WebhookAt: math.MinInt64}
	raw, err := encodeOverflowed(&st)
	if err != nil || len(raw) > maxOverflowedBytes || !st.Overflowed {
		t.Fatalf("the last form has %d bytes (%v), overflowed %t, want it marked within %d bytes", len(raw), err, st.Overflowed, maxOverflowedBytes)
	}
}

func TestAnOverflowMarkerFitsARecordAlreadyAtItsExactBound(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	for i, row := range []struct {
		name           string
		whole, history bool
		unbounded      bool
	}{
		{name: "current", whole: true},
		{name: "legacy with run history", history: true},
		{name: "legacy without run history"},
		{name: "past its bound by an earlier listener's marks", unbounded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := head{"example-org", "example-repo", strconv.Itoa(226 + i), heldCommit}
			st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, RunsWhole: row.whole,
				Checks: map[string]Check{"test": {CheckRunID: 1, Status: "completed", Conclusion: "success"}},
				Claim:  &SettlementClaim{ID: "claim", Generation: 1, Verify: true}, VerifiedRev: 2, SettledHash: "snapshot"}
			if row.history {
				st.Runs = map[string][]Check{"test": {{CheckRunID: 3, Status: "completed", Conclusion: "success"}}}
				st.JobAttempts = map[checkRunID]int{3: 2}
				st.DroppedRuns = map[string][]checkRunID{"10": {4}}
			}
			raw, err := encodeRecord(&st)
			if err != nil {
				t.Fatal(err)
			}
			check := st.Checks["test"]
			check.URL = strings.Repeat("x", maxRecordBytes-len(raw))
			st.Checks["test"] = check
			raw, err = encodeRecord(&st)
			if err != nil || len(raw) != maxRecordBytes {
				t.Fatalf("fixture size = %d, error = %v, want exactly %d bytes", len(raw), err, maxRecordBytes)
			}
			if row.unbounded {
				st.Claim = &SettlementClaim{ID: id.New(), Hash: strings.Repeat("0", 64), Generation: 1, ClaimedAt: s.clock.Now().UnixMilli(), Verify: true}
				st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = 9, s.clock.Now().UnixNano(), s.clock.Now().UnixMilli()
				st.VerifyStopped, st.VerifyStops, st.VerifyRetryAt, st.SettledRunsHash = strings.Repeat("1", 64), 2, s.clock.Now().UnixMilli(), "runs"
				st.Generation, st.EmittedCount, st.SettledEmitted = 7, 3, true
				st.LastEventAt, st.Webhook, st.WebhookAt = s.clock.Now().UnixMilli(), true, s.clock.Now().Add(-time.Minute).UnixMilli()
				st.RepositoryID, st.RepositoryNodeID = "1146927990", strings.Repeat("n", maxOverflowedBytes)
				if raw, err = encodeRecord(&st); err != nil || len(raw) <= 2*maxRecordBytes {
					t.Fatalf("fixture size = %d, error = %v, want past %d bytes", len(raw), err, 2*maxRecordBytes)
				}
				st = State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Generation: 7, EmittedCount: 3, SettledEmitted: true,
					LastEventAt: st.LastEventAt, Webhook: true, WebhookAt: st.WebhookAt,
					Checks: map[string]Check{}, Suites: map[string]Suite{}, Overflowed: true, Schema: recordSchema}
			}
			if _, err := s.kv().Put(h.key(), raw); err != nil {
				t.Fatalf("seed the exact-bound record: %v", err)
			}
			_, err = s.Record(t.Context(), contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
				CheckName: "deploy", CheckRunID: 2, Status: "completed", Conclusion: "success",
			})
			if !errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("record answered %v, want a size refusal", err)
			}
			limit := maxRecordBytes
			if !row.whole && !row.history {
				limit = maxOverflowedBytes
			}
			if size := recordLen(t, s, h); size > limit {
				t.Fatalf("overflow marker write is %d bytes, past its %d-byte bound", size, limit)
			}
			got := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if !got.Overflowed || got.head() != st.head() || !reflect.DeepEqual(got.Claim, st.Claim) ||
				got.VerifiedRev != st.VerifiedRev || got.SettledHash != st.SettledHash || got.Checks["test"] != st.Checks["test"] {
				t.Fatal("overflow marker did not preserve the head, current check, and verification state")
			}
			if row.unbounded && !reflect.DeepEqual(got, st) {
				t.Fatalf("the record keeps %+v, want only its head, its counters, its times and the mark: %+v", got, st)
			}
			if len(got.Runs)+len(got.JobAttempts)+len(got.DroppedRuns) != 0 {
				t.Fatal("the overflow marker retained run history to the point that it could exceed the bound")
			}
			_, err = s.Record(t.Context(), contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
				CheckName: "test", CheckRunID: 1, Status: "completed", Conclusion: "success",
				ObservedAt: packAt(0, 3), URL: "https://example.org/checks/1",
			})
			if !errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("a write that would otherwise fit an overflowed record answered %v, want a refusal", err)
			}
		})
	}
}

func TestATrimmedRecordAtItsBoundIsMarkedOverflowedWithinIt(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name  string
		write func(r *missedRig, h head) error
	}{
		{"a delivery", func(r *missedRig, h head) error { return record(r.store, appRun(h, "deploy", 2, "success")) }},
		{"a hold", func(r *missedRig, h head) error {
			writer := &Writer{store: r.store, requests: newVerifyWatch(r.t)}
			_, err := writer.MarkHeld(r.t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, 1, streamOf(r.t, writer))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4980+i)
			st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, RunsWhole: true,
				Suites: map[string]Suite{"501": {ID: "501", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", TrimmedAttempt: 1, TrimmedThrough: 108}}}
			var raw []byte
			for size := 1; len(raw) != maxRecordBytes; size += maxRecordBytes - len(raw) {
				st.Checks = map[string]Check{"test": {CheckRunID: 1, Status: "completed", Conclusion: "success", URL: strings.Repeat("x", size)}}
				var err error
				if raw, err = encodeRecord(&st); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.store.kv().Put(h.key(), raw); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := tc.write(r, h); !errors.Is(err, contracts.ErrCIRecordBound) {
					t.Fatalf("the write answered %v, want it refused at the record's bound", err)
				}
				wire := storedWire(t, r.store, h)
				_, marked := wire["suites"].(map[string]any)[packedSuiteID]
				_, kept := wire["checks"].(map[string]any)["test"]
				if size := recordLen(t, r.store, h); size > maxRecordBytes || wire["overflowed"] != true || marked || !kept {
					t.Fatalf("the record has %d bytes, is overflowed %v, holds the suite %s %t and its check %t; want at most %d bytes, overflowed, without the suite and with the check",
						size, wire["overflowed"], packedSuiteID, marked, kept, maxRecordBytes)
				}
			}
			if got := r.settle(h); got != 0 {
				t.Fatalf("an overflowed record published %d settlements, want none", got)
			}
		})
	}
}

func TestAStorageSizeRefusalDoesNotAcknowledgeTheCheckRun(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "228", heldCommit}
	if _, err := s.Record(t.Context(), contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		CheckName: "test", CheckRunID: 1, Status: "completed", Conclusion: "success",
	}); err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	small := stream.Config
	small.MaxMsgSize = 1024
	if _, err := js.UpdateStream(&small); err != nil {
		t.Fatalf("lower the storage value bound: %v", err)
	}
	body := checkRunBody(t, h, "test", 2, 4242, 0, "https://example.org/"+strings.Repeat("x", 1200), packAt(0, 2))
	if code := postCheckRun(t, s, body); code != http.StatusServiceUnavailable {
		t.Fatalf("storage layer refused a value under the CI record bound, and the webhook answered %d, want 503", code)
	}
	if got := getState(t, s, h.owner, h.repo, h.number, h.sha); got.Overflowed || got.Checks["test"].CheckRunID != 1 {
		t.Fatalf("the storage refusal changed the record: overflowed=%t, run=%d", got.Overflowed, got.Checks["test"].CheckRunID)
	}
	if _, err := js.UpdateStream(&stream.Config); err != nil {
		t.Fatalf("restore the storage value bound: %v", err)
	}
	if code := postCheckRun(t, s, body); code != http.StatusOK {
		t.Fatalf("the retry answered %d after storage could accept the value, want 200", code)
	}
	if got := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks["test"].CheckRunID; got != 2 {
		t.Fatalf("the retry left run %d, want run 2", got)
	}
}

func TestAnOverflowedRecordReportsRefusalsOfStatusesAndNotes(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "230", heldCommit}
	st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Overflowed: true}
	raw, err := encodeRecord(&st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.kv().Put(h.key(), raw); err != nil {
		t.Fatal(err)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.Overflowed })

	records, err := s.RecordStatusHeld(t.Context(), contracts.StatusObservation{
		Owner: h.owner, Repo: h.repo, SHA: h.sha, Context: "deploy", State: "success",
	})
	if len(records) != 0 || !errors.Is(err, contracts.ErrCIRecordBound) {
		t.Fatalf("status answered %d records and returned %v, want the record's permanent refusal", len(records), err)
	}
	if _, err := s.NoteDroppedRun(t.Context(), droppedRun(h, h.number, 100)); !errors.Is(err, contracts.ErrCIRecordBound) {
		t.Fatalf("dropped-run note returned %v, want the record's permanent refusal", err)
	}
	if _, err := s.NoteJobAttempt(t.Context(), contracts.JobAttempt{
		Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 101, Attempt: 2,
	}); !errors.Is(err, contracts.ErrCIRecordBound) {
		t.Fatalf("job-attempt note returned %v, want the record's permanent refusal", err)
	}
}

func TestANoteReachesTheCommitsOtherRecordsPastAnOverflowedOne(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	overflowed := head{"example-org", "example-repo", "232", heldCommit}
	open := head{"example-org", "example-repo", "233", heldCommit}
	for _, h := range []head{overflowed, open} {
		st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Overflowed: h == overflowed}
		raw, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.kv().Put(h.key(), raw); err != nil {
			t.Fatal(err)
		}
		waitCached(t, s, h.key(), func(State) bool { return true })
	}

	if _, err := s.NoteJobAttempt(t.Context(), contracts.JobAttempt{
		Owner: open.owner, Repo: open.repo, SHA: open.sha, JobID: 101, Attempt: 2,
	}); !errors.Is(err, contracts.ErrCIRecordBound) {
		t.Fatalf("job-attempt note returned %v, want the overflowed record's refusal", err)
	}
	if _, err := s.NoteDroppedRun(t.Context(), droppedRun(open, "", 100)); !errors.Is(err, contracts.ErrCIRecordBound) {
		t.Fatalf("dropped-run note returned %v, want the overflowed record's refusal", err)
	}
	st := getState(t, s, open.owner, open.repo, open.number, open.sha)
	if st.JobAttempts[101] != 2 || !slices.Equal(st.DroppedRuns["9000"], []checkRunID{100}) {
		t.Fatalf("the record of #%s holds job attempts %v and dropped runs %v, want both notes past the overflowed #%s",
			open.number, st.JobAttempts, st.DroppedRuns, overflowed.number)
	}
	if got := getState(t, s, overflowed.owner, overflowed.repo, overflowed.number, overflowed.sha); len(got.JobAttempts) != 0 || len(got.DroppedRuns) != 0 {
		t.Fatalf("the overflowed record took a note: job attempts %v, dropped runs %v", got.JobAttempts, got.DroppedRuns)
	}
}

func wantListed(t *testing.T, sum Summary, id uint64, conclusion string) {
	t.Helper()
	run, listed := listedRuns(sum)[id]
	if want := fmt.Sprintf("https://example-host/runs/%d", id); !listed || run.Conclusion != conclusion || run.URL != want {
		t.Errorf("the settlement lists run %d as %+v (%t), want its own %s and its own link %s", id, run, listed, conclusion, want)
	}
}

// A record past its bound reports what the same runs report within it: an older failure whose start
// is unknown, each replaced run by its id, and a failure whose replacement a later re-run takes back.
func TestAPackedRecordReportsEachRunAsAPlainOneDoes(t *testing.T) {
	t.Parallel()
	for _, workflowRuns := range []int{0, 45} {
		t.Run(fmt.Sprintf("beside %d other workflow runs", workflowRuns), func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4790+workflowRuns)
			replaced := concludedRun(h, "deploy", 301, "503", "failure", "01:00", "03:00")
			for _, suite := range []struct {
				id, began, ended string
				run              contracts.CIObservation
			}{
				{"501", "", "2026-11-19T15:03:00Z", concludedRun(h, "smoke", 101, "501", "failure", "01:00", "03:00")},
				{"502", "2026-11-19T15:05:00Z", "2026-11-19T15:08:00Z", concludedRun(h, "smoke", 201, "502", "success", "06:00", "08:00")},
				{"503", "2026-11-19T15:00:00Z", "2026-11-19T15:03:00Z", replaced},
				{"504", "2026-11-19T15:05:00Z", "2026-11-19T15:08:00Z", concludedRun(h, "deploy", 401, "504", "success", "06:00", "08:00")},
			} {
				r.attempt(h, suite.id, 1, suite.began)
				r.record(suite.run, completedSuite(h, suite.id, 1, suite.ended))
				r.attemptEnds(h, suite.id, 1, suite.ended)
			}
			passed, superseded := 2, []uint64{301}
			for i := range workflowRuns {
				recordPackSuite(t, r.store, h, i)
				for j := range packJobs {
					if i < workflowRuns-1 {
						superseded = append(superseded, packRunID(i, j))
					}
				}
			}
			if workflowRuns > 0 {
				passed += len(packJobs)
			}
			wantStoredPacked(t, r.store, h, workflowRuns > 0)
			recorded := getState(t, r.store, h.owner, h.repo, h.number, h.sha)

			sum := r.wantSettled(h, 1, RunCounts{Passed: passed, Failed: 1}, "with an older failure of no recorded start")
			wantListed(t, sum, 101, "failure")
			if !slices.Equal(sum.SupersededRunIDs, superseded) {
				t.Errorf("the settlement names the replaced runs %v, want %v", sum.SupersededRunIDs, superseded)
			}
			wantStoredPacked(t, r.store, h, workflowRuns > 0)
			if settled := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !reflect.DeepEqual(settled.Runs, recorded.Runs) || !settled.SettledEmitted {
				t.Fatalf("after the claim and the settlement the record holds %d names of runs, settled %t; want the runs it held before", len(settled.Runs), settled.SettledEmitted)
			}

			conn, cleanup := connectNATS(t)
			t.Cleanup(cleanup)
			r.store = openStore(t, conn, WithClock(r.fake), WithVerify(false))
			late := replaced
			late.Status, late.Conclusion, late.CompletedAt, late.ObservedAt = "in_progress", "", "", "2026-11-19T15:01:00Z"
			r.record(late)
			if got := r.settle(h); got != 1 {
				t.Fatalf("after a restart and a late delivery of a replaced run the head published %d settlements, want the 1 it had", got)
			}

			r.attempt(h, "504", 2, "2026-11-19T15:20:00Z")
			skipped := concludedRun(h, "deploy", 402, "504", "skipped", "20:30", "20:30")
			skipped.RunAttempt = 2
			r.record(skipped, completedSuite(h, "504", 1, "2026-11-19T15:22:00Z"))
			r.attemptEnds(h, "504", 2, "2026-11-19T15:22:00Z")
			sum = r.wantSettled(h, 2, RunCounts{Passed: passed - 1, Failed: 2, Skipped: 1}, "after the replacing run's re-run skipped the job")
			wantListed(t, sum, 301, "failure")
			wantListed(t, sum, 101, "failure")
		})
	}
}

func gzipped(t *testing.T, raw []byte) []byte {
	t.Helper()
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

// A record whose packed run list is gone or cannot be read, and one whose runs an earlier build
// dropped, holds no whole run list whatever it says of itself: it settles nothing until a listing
// of the head brings the runs back.
func TestARecordThatLostItsRunsSettlesNothingUntilAListing(t *testing.T) {
	t.Parallel()
	const workflowRuns = 45
	r, seed := newMissedRig(t), missedHead(4900)
	for i := range workflowRuns {
		recordPackSuite(t, r.store, seed, i)
	}
	wantStoredPacked(t, r.store, seed, true)
	want := getState(t, r.store, seed.owner, seed.repo, seed.number, seed.sha)
	data, _, err := packRuns(want.Runs)
	if err != nil {
		t.Fatal(err)
	}
	list, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(list)
	if err != nil {
		t.Fatal(err)
	}
	unsettled, err := json.Marshal(storedWire(t, r.store, seed))
	if err != nil {
		t.Fatal(err)
	}
	r.wantSettled(seed, 1, RunCounts{Passed: len(packJobs)}, "the record before any of its runs is lost")
	flipped := slices.Clone(data)
	flipped[len(flipped)/2] ^= 0xff
	holding := func(data []byte) func(map[string]any) {
		return func(wire map[string]any) { wire["packed_runs"] = map[string]any{"whole": true, "data": data} }
	}
	for i, tc := range []struct {
		name string
		edit func(wire map[string]any)
	}{
		{"an earlier build wrote a packed record again", func(wire map[string]any) { delete(wire, "packed_runs") }},
		{"an earlier build dropped the runs of replaced suites", func(wire map[string]any) {
			delete(wire, "packed_runs")
			delete(wire["suites"].(map[string]any), packedSuiteID)
			for i := range workflowRuns - 1 {
				suite := wire["suites"].(map[string]any)[packSuiteID(i)].(map[string]any)
				suite["trimmed_attempt"], suite["trimmed_through"] = 1, packRunID(i, len(packJobs)-1)
			}
		}},
		{"an earlier build dropped an attempt's runs, and a later attempt ended", func(wire map[string]any) {
			delete(wire, "packed_runs")
			delete(wire["suites"].(map[string]any), packedSuiteID)
			for i := range workflowRuns - 1 {
				suite := wire["suites"].(map[string]any)[packSuiteID(i)].(map[string]any)
				suite["trimmed_through"] = packRunID(i, len(packJobs)-1)
			}
		}},
		{"the packed list is cut short", holding(data[:len(data)/2])},
		{"a byte of the packed list changed", holding(flipped)},
		{"the packed list is no run list", holding(gzipped(t, []byte(`{"key":"test"}`)))},
		{"the packed list holds no run", holding(gzipped(t, []byte(`[]`)))},
		{"the packed list unpacks past its cap", holding(gzipped(t, append(raw, bytes.Repeat([]byte(" "), maxUnpackedRunBytes)...)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := missedHead(4901 + i)
			var wire map[string]any
			if err := json.Unmarshal(unsettled, &wire); err != nil {
				t.Fatal(err)
			}
			wire["number"], wire["sha"], wire["runs_whole"] = h.number, h.sha, true
			tc.edit(wire)
			edited, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.store.kv().Put(h.key(), edited); err != nil {
				t.Fatal(err)
			}
			published := r.pub.count()
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if st.RunsWhole || len(st.Runs) != 0 || SettlementReady(st) || r.settle(h) != published {
				t.Fatalf("a record that lost its runs reads whole %t with %d names of runs, ready %t, and published %d settlements; want none of these",
					st.RunsWhole, len(st.Runs), SettlementReady(st), r.pub.count()-published)
			}
			later := appRun(h, "later", 900, "success")
			r.record(later)
			wantMissing := func(when string) {
				t.Helper()
				if _, held := storedWire(t, r.store, h)["suites"].(map[string]any)[packedSuiteID]; !held {
					t.Fatalf("%s the record lets an earlier listener settle what is left", when)
				}
				if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.RunsWhole || r.settle(h) != published {
					t.Fatalf("%s the record reads whole %t and published %d settlements, want neither", when, st.RunsWhole, r.pub.count()-published)
				}
			}
			wantMissing("once this build wrote it,")
			var back []int
			for i := range workflowRuns - 1 {
				back = append(back, i+1)
			}
			recordPackSuite(t, r.store, h, back...)
			wantStoredPacked(t, r.store, h, true)
			wantMissing("packed again without the runs of one workflow run,")
			var short []contracts.CIObservation
			for _, i := range back {
				runs, _, _ := packSuite(h, i)
				for j := range runs {
					runs[j].URL = packURL(h, i, j, 0)
				}
				short = append(short, runs...)
			}
			recordAtOnce(t, r.store, h, short)
			wantStoredPacked(t, r.store, h, false)
			wantMissing("small enough to be plain again,")

			listing := HeadListing{Runs: []contracts.CIObservation{later}}
			for i := range workflowRuns {
				runs, _, suite := packSuite(h, i)
				listing.Runs, listing.Suites = append(listing.Runs, runs...), append(listing.Suites, suite)
			}
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), st.head(), listing); err != nil {
				t.Fatalf("list the head: %v", err)
			}
			r.record(appRun(h, "last", 901, "success"))
			sum := r.wantSettled(h, published+1, RunCounts{Passed: len(packJobs) + 2}, "after a listing of the head")
			if want := (workflowRuns - 1) * len(packJobs); len(sum.SupersededRunIDs) != want {
				t.Fatalf("after a listing the settlement names %d replaced runs, want %d", len(sum.SupersededRunIDs), want)
			}
			wantStoredPacked(t, r.store, h, true)
		})
	}
}

// A packed list with an entry that names no run is no run list: beside a passed check of an App with
// no suite, which nothing else holds, the record stays incomplete and never reports all passed.
func TestAPackedListWithAnEntryThatNamesNoRunIsNeverWhole(t *testing.T) {
	t.Parallel()
	const run = `{"key":"other","run":{"check_run_id":7,"app_id":"4242","status":"completed","conclusion":"success"}}`
	r := newMissedRig(t)
	for i, list := range []string{
		`[{}]`,
		`[null]`,
		`[{"key":"test","run":{}}]`,
		`[{"key":"test","run":{"status":"completed","conclusion":"success"}}]`,
		`[{"key":"test","run":{"check_run_id":7}}]`,
		`[{"run":{"check_run_id":7,"status":"completed","conclusion":"success"}}]`,
		`[` + run + `,{}]`,
		`[` + run + `]`,
	} {
		h, whole := missedHead(4960+i), list == `[`+run+`]`
		r.record(passedAppRun(h))
		wire := storedWire(t, r.store, h)
		wire["packed_runs"] = map[string]any{"whole": true, "data": gzipped(t, []byte(list))}
		wire["runs_whole"], wire["suites"] = false, map[string]any{packedSuiteID: map[string]any{"id": packedSuiteID, "app_id": contracts.GithubActionsAppID, "status": "packed"}}
		edited, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.kv().Put(h.key(), edited); err != nil {
			t.Fatal(err)
		}
		if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.RunsWhole != whole || (len(st.Runs) > 0) != whole {
			t.Errorf("the packed list %s reads as whole %t with %d names of runs, want whole %t", list, st.RunsWhole, len(st.Runs), whole)
		}
		published := r.pub.count()
		if r.settle(h) > published && saysIncomplete(r.settled()) == whole {
			t.Errorf("the packed list %s settles as %+v, incomplete %t, want %t", list, *r.settled().RunCounts, whole, !whole)
		}
	}
}

// The largest head seen so far had 361 workflow runs with 4,624 check runs. A record of that size,
// with ids, links and times that repeat no more than GitHub's do, fits its bound and gives back
// every field it was given.
func TestALargeHeadsRecordFitsPackedAndComesBackWhole(t *testing.T) {
	t.Parallel()
	const suites, jobs = 361, 13
	random := rand.New(rand.NewPCG(1, 2))
	began := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	at := func(seconds int) string { return began.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339) }
	want := State{Owner: "example-org", Repo: "example-repo", Number: "223", SHA: heldCommit, RunsWhole: true, Webhook: true,
		LastEventAt: began.UnixMilli(), Generation: 9, VerifiedRev: 7, VerifiedStream: 3, SettledHash: "snapshot",
		Claim:  &SettlementClaim{ID: "claim", Generation: 9, Verify: true},
		Checks: map[string]Check{}, Runs: map[string][]Check{}, Suites: map[string]Suite{}, SuiteFacts: map[string]SuiteFacts{},
		JobAttempts: map[checkRunID]int{}, DroppedRuns: map[string][]checkRunID{}}
	run, suite, workflowRun := uint64(162_000_000_000), 141_900_000_000, 52_474_000_000
	for i := range suites {
		suite, workflowRun = suite+random.IntN(900_000), workflowRun+random.IntN(400_000)
		id, started := strconv.Itoa(suite), i*280+random.IntN(280)
		want.Suites[id] = Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure",
			ObservedAt: at(started + 900 + random.IntN(3000)), LatestRuns: jobs, CompletedAttempt: 1}
		want.SuiteFacts[id] = SuiteFacts{Path: packWorkflow, Event: "workflow_dispatch", RunID: strconv.Itoa(workflowRun),
			Attempts: []Attempt{{Number: 1, StartedAt: at(started), EndedAt: at(started + 900 + random.IntN(3000))}}}
		for j := range jobs {
			run += uint64(1 + random.IntN(400_000))
			name, start := fmt.Sprintf("platform %02d / test the tree", j), started+random.IntN(600)
			end := at(start + random.IntN(2400))
			check := Check{Name: name, CheckRunID: checkRunID(run), AppID: contracts.GithubActionsAppID, SuiteID: id,
				URL:    fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/%d/job/%d", workflowRun, run),
				Status: "completed", Conclusion: []string{"success", "success", "failure", "skipped", "cancelled"}[random.IntN(5)],
				StartedAt: at(start), CompletedAt: end, ObservedAt: end, RunAttempt: 1 + i%2}
			if i == suites-1 {
				want.Checks[name] = check
				continue
			}
			want.Runs[name] = append(want.Runs[name], check)
			if i%2 == 1 && j == 0 {
				want.JobAttempts[check.CheckRunID], want.DroppedRuns[id] = 2, []checkRunID{check.CheckRunID + 1}
			}
		}
	}
	marked := want.Runs["platform 00 / test the tree"]
	marked[0].MergeWindow, marked[1].MergeBot = true, true
	marked[2].BeforeCIOKEnd = CIOKRun{ConcludedRun: ConcludedRun{CheckRunID: 5, Conclusion: "success", URL: "https://example.org/5", ObservedAt: at(1)}, StartedAt: at(0)}
	marked[3].URL, marked[3].Name = "", ""

	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d runs in %d workflow runs: %d bytes plain, %d stored, of the %d allowed", suites*jobs, suites, plainLen(t, want), len(raw), maxRecordBytes)
	if len(raw) > maxRecordBytes {
		t.Fatalf("the record is %d bytes, past its %d-byte bound", len(raw), maxRecordBytes)
	}
	var got State
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("the packed record does not give back the record it was given")
	}
	before, after := projectRuns(want), projectRuns(got)
	if !reflect.DeepEqual(before, after) || got.Hash() != want.Hash() || !reflect.DeepEqual(membershipGaps(got, after.runs, ""), membershipGaps(want, before.runs, "")) {
		t.Fatal("the packed record projects other runs, another snapshot or other gaps")
	}
}

// An earlier build could settle a packed record that never held each run, once it fits plain again, so the next write of
// the store that packed it keeps the suite that holds that build back.
func TestARecordPackedBeforeItHeldEachRunStaysMarkedWhenItFitsPlain(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := missedHead(4990)
	putRecord(t, s, h, func(st *State) { st.RunsWhole = false })
	var short []contracts.CIObservation
	workflowRuns := make([]int, 45)
	for i := range workflowRuns {
		workflowRuns[i] = i
		runs, _, _ := packSuite(h, i)
		for j := range runs {
			runs[j].URL = packURL(h, i, j, 0)
		}
		short = append(short, runs...)
	}
	recordPackSuite(t, s, h, workflowRuns...)
	wantStoredPacked(t, s, h, true)
	recordAtOnce(t, s, h, short)
	wantStoredPacked(t, s, h, false)
	if _, marked := storedWire(t, s, h)["suites"].(map[string]any)[packedSuiteID]; !marked {
		t.Fatal("the record lets an earlier listener settle what it holds, though it never held each run")
	}
}

// A string with a byte that is no UTF-8 decodes to another string than the write held. In a packed record a replaced run is
// only in the compressed list, so the stored bytes do not show it, and the next write must decode the record.
func TestAWriteAfterAPackedRecordWithAnInvalidByteDecodesTheStoredRecord(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{owner: "example-org", repo: "example-repo", number: "91", sha: strings.Repeat("9", 40)}
	workflowRuns := make([]int, 48)
	for i := range workflowRuns {
		workflowRuns[i] = i
	}
	recordPackSuite(t, s, h, workflowRuns...)
	unit := func(id uint64, url, at string) contracts.CIObservation {
		return contracts.CIObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			CheckName: "unit", CheckRunID: id, URL: url, Status: "completed", Conclusion: "success", ObservedAt: at,
		}
	}
	replaced, current := unit(2_000_000, "https://example-host/checks/\xff", packAt(50, 1)), unit(2_000_001, "https://example-host/checks/unit", packAt(50, 2))
	if _, err := s.recordRuns(t.Context(), []contracts.CIObservation{replaced, current}); err != nil {
		t.Fatalf("record two runs of one check: %v", err)
	}
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(h.owner, h.repo, h.number, h.sha))
	if err != nil {
		t.Fatalf("read the stored record: %v", err)
	}
	if !bytes.Contains(entry.Value(), []byte(`"packed_runs":{"whole"`)) || bytes.Contains(entry.Value(), utf8Replacement) {
		t.Fatalf("the stored record of %d bytes is plain or shows the replaced byte, so this test proves nothing of the compressed list", len(entry.Value()))
	}
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "vet", "2000002", "https://example-host/checks/vet", "completed", "success", ""); err != nil {
		t.Fatalf("record the next run: %v", err)
	}
	runs := getState(t, s, h.owner, h.repo, h.number, h.sha).Runs["unit"]
	if !slices.ContainsFunc(runs, func(run Check) bool {
		return run.CheckRunID == checkRunID(replaced.CheckRunID) && run.URL == "https://example-host/checks/\uFFFD"
	}) {
		t.Fatalf("the record holds the runs %+v of the check, want the replaced one with U+FFFD in its link", runs)
	}
}

func TestARecordIsPackedFromTheFirstBytePastItsBoundOn(t *testing.T) {
	t.Parallel()
	for _, past := range []int{0, 1, 2 * maxRecordBytes} {
		st := State{Owner: "example-org", Repo: "example-repo", Number: "226", SHA: heldCommit, RunsWhole: true, Runs: map[string][]Check{}}
		for i := range 1500 {
			st.Runs["test"] = append(st.Runs["test"], Check{CheckRunID: checkRunID(i + 1), URL: "x", Status: "completed"})
		}
		st.Runs["test"][0].URL = strings.Repeat("x", 1+maxRecordBytes+past-plainLen(t, st))
		raw, _, err := sealRecord("at the bound", &st, false, 0)
		if err != nil {
			t.Fatalf("a record %d bytes past its bound: %v", past, err)
		}
		if packed := bytes.Contains(raw, []byte(`"packed_runs"`)); packed != (past > 0) || !packed && len(raw) != maxRecordBytes {
			t.Fatalf("a record %d bytes past its bound is stored packed %t in %d bytes, want it packed only past the bound", past, packed, len(raw))
		}
		var stored State
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatalf("decode the record %d bytes past its bound: %v", past, err)
		}
		if !reflect.DeepEqual(stored.Runs, st.Runs) || !stored.RunsWhole {
			t.Fatalf("the record %d bytes past its bound gives back %d runs, whole %t, want each of its %d", past, len(stored.Runs["test"]), stored.RunsWhole, len(st.Runs["test"]))
		}
	}
}

// A record whose run list no packing brings within its bound is refused openly, and keeps the runs
// it held.
func TestARunListThatPackingCannotFitIsRefused(t *testing.T) {
	t.Parallel()
	st := State{Owner: "example-org", Repo: "example-repo", Number: "224", SHA: heldCommit, RunsWhole: true, Runs: map[string][]Check{}}
	for i := range 2600 {
		st.Runs["test"] = append(st.Runs["test"], Check{CheckRunID: checkRunID(i + 1), URL: strings.Repeat("x", 1700), Status: "completed"})
	}
	size := fmt.Sprintf("would be %d bytes", plainLen(t, st))
	if _, _, err := sealRecord("past the cap", &st, false, 0); !errors.Is(err, bus.ErrTooLarge) || !strings.Contains(err.Error(), size) {
		t.Fatalf("a run list past what a read unpacks answered %v, want a refusal that says the record %s", err, size)
	}

	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "225", heldCommit}
	random := rand.New(rand.NewPCG(3, 4))
	noise := func() string {
		text := make([]byte, 6000)
		for i := range text {
			text[i] = "0123456789abcdef"[random.IntN(16)]
		}
		return string(text)
	}
	recorded, packed := 0, false
	var refused error
	for refused == nil && recorded < 200 {
		if recorded > 0 {
			_, packed = storedWire(t, s, h)["packed_runs"]
		}
		_, refused = s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", s.marked(byWebhook, func(st *State) bool {
			applied, _ := s.applyCheckRun(st, contracts.CIObservation{CheckName: "test", CheckRunID: uint64(recorded + 1), AppID: "4242",
				URL: "https://example.org/" + noise(), Status: "completed", Conclusion: "success", ObservedAt: packAt(recorded, 0)})
			return applied
		}))
		if refused == nil {
			recorded++
		}
	}
	got := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !errors.Is(refused, contracts.ErrCIRecordBound) || !packed || !got.Overflowed || len(got.Runs["test"])+1 != recorded {
		t.Fatalf("after %d runs with links that compress by half the write answered %v; the record was packed %t, is overflowed %t and holds %d runs, want an open refusal of a packed record that keeps its runs",
			recorded, refused, packed, got.Overflowed, len(got.Runs["test"])+1)
	}
}

// A build from before packed run lists reads a packed record without the list, and writes the record
// back without it. It settles nothing from either, nor from what this build then writes, until a
// listing brings the runs: here the current failure of a second App is in the list alone, under a
// name whose newest run passed.
func TestABuildThatCannotReadAPackedListSettlesNothing(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(4950)
	var runs []contracts.CIObservation
	for i := range 260 {
		run := concludedRun(h, "deploy", uint64(101+i), "", "success", "01:00", "03:00")
		run.AppID, run.ObservedAt, run.URL = "4242", packAt(i, 0), run.URL+"?"+strings.Repeat("x", 1400)
		if i == 0 {
			run.AppID, run.Conclusion = "4343", "failure"
		}
		runs = append(runs, run)
	}
	recordAtOnce(t, r.store, h, runs)
	wantStoredPacked(t, r.store, h, true)
	type earlierBuildsState State
	asEarlierBuild := func() State {
		entry, err := r.store.kv().Get(h.key())
		if err != nil {
			t.Fatal(err)
		}
		var read earlierBuildsState
		if err := json.Unmarshal(entry.Value(), &read); err != nil {
			t.Fatal(err)
		}
		return State(read)
	}
	wantHeldThere := func(when string) {
		t.Helper()
		if st := asEarlierBuild(); st.Overflowed || waitsOnRun(currentRuns(st)) || SettlementReady(st) {
			t.Fatalf("%s, an earlier build reads the record overflowed %t and ready %t, want it open to deliveries and held", when, st.Overflowed, SettlementReady(st))
		}
	}
	wantHeldThere("with its packed list")
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !SettlementReady(st) || !st.RunsWhole {
		t.Fatalf("this build reads the record ready %t and whole %t, want both", SettlementReady(st), st.RunsWhole)
	}

	rewritten, err := json.Marshal(earlierBuildsState(asEarlierBuild()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.kv().Put(h.key(), rewritten); err != nil {
		t.Fatal(err)
	}
	wantHeldThere("after an earlier build's write")
	later := appRun(h, "later", 900, "success")
	r.record(later)
	wantHeldThere("after this build's next write")
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.RunsWhole || st.Checks["later"].CheckRunID != 900 {
		t.Fatalf("this build reads the record whole %t with run %d of the later check, want it incomplete with run 900", st.RunsWhole, st.Checks["later"].CheckRunID)
	}
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
		HeadListing{Runs: append(runs[:1:1], runs[len(runs)-1], later)}); err != nil {
		t.Fatalf("list the head: %v", err)
	}
	if st := asEarlierBuild(); !st.RunsWhole || !SettlementReady(st) || len(st.Runs["deploy"]) != 1 {
		t.Fatalf("after a listing an earlier build reads the record whole %t, ready %t, with %d earlier runs; want the listed runs, whole and ready", st.RunsWhole, SettlementReady(st), len(st.Runs["deploy"]))
	}
}

// Each write of a record is held to its bound, a claim of a settlement and Dispatch's hold of a
// verify request too: one that would take a packed record past it marks the record overflowed
// instead, with the runs it held, and settles nothing. A write that takes nothing more of the
// bound still lands, so a claim on a record already past it is released.
func TestAMarkOfASettlementKeepsAPackedRecordWithinItsBound(t *testing.T) {
	t.Parallel()
	const refusal = "ci record refused a settlement's mark past its bound"
	full := func(t *testing.T, r *missedRig, h head, room int) State {
		t.Helper()
		r.store.logger = r.logger
		for i := range 45 {
			recordPackSuite(t, r.store, h, i)
		}
		wantStoredPacked(t, r.store, h, true)
		fill := func(n int) func(*State) {
			return func(st *State) {
				st.Statuses = map[string]Status{"ci/padding": {Context: "ci/padding", State: "success", Description: strings.Repeat("x", n)}}
			}
		}
		r.put(h, fill(1))
		r.put(h, fill(1+maxRecordBytes-room-recordLen(t, r.store, h)))
		if size := recordLen(t, r.store, h); size != maxRecordBytes-room {
			t.Fatalf("the record is %d bytes, want %d short of its bound", size, room)
		}
		return getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	}
	claimLen := func(t *testing.T, claim SettlementClaim) int {
		t.Helper()
		raw, err := json.Marshal(claim)
		if err != nil {
			t.Fatal(err)
		}
		return len(`"claim":,`) + len(raw)
	}
	wantRefused := func(t *testing.T, r *missedRig, h head, before State) {
		t.Helper()
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if size := recordLen(t, r.store, h); !st.Overflowed || st.RunsWhole || size > maxRecordBytes || !reflect.DeepEqual(st.Runs, before.Runs) {
			t.Fatalf("the record is overflowed %t, whole %t and %d bytes, and holds %d names of runs; want it overflowed within its %d bytes, with each run kept",
				st.Overflowed, st.RunsWhole, size, len(st.Runs), maxRecordBytes)
		}
		if lines := strings.Count(r.logs.String(), refusal); lines != 1 {
			t.Fatalf("%d lines name the refusal, want 1:\n%s", lines, r.logs.String())
		}
	}

	for i, tc := range []struct {
		name string
		room int
	}{{"the mark that it overflowed fits", 40}, {"no byte is left", 0}} {
		t.Run("a claim is refused where "+tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4960+i)
			before := full(t, r, h, tc.room)
			for range 2 {
				if got := r.settle(h); got != 0 {
					t.Fatalf("a head whose claim does not fit its record published %d settlements, want none", got)
				}
				wantRefused(t, r, h, before)
			}
		})
	}

	t.Run("a claim that fits settles", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4962)
		hash := strings.Repeat("0", 64)
		full(t, r, h, claimLen(t, SettlementClaim{Hash: hash, Generation: 100, ClaimedAt: r.fake.Now().UnixMilli()}))
		if got := r.settle(h); got != 1 {
			t.Fatalf("the head published %d settlements, want 1", got)
		}
		if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.Overflowed || !st.RunsWhole || !st.SettledEmitted || recordLen(t, r.store, h) > maxRecordBytes {
			t.Fatalf("the settled record is overflowed %t, whole %t, marked settled %t and %d bytes", st.Overflowed, st.RunsWhole, st.SettledEmitted, recordLen(t, r.store, h))
		}
	})

	t.Run("a hold of a claimed head is refused, and its claim released", func(t *testing.T) {
		r, h := newMissedRig(t, WithVerify(true)), head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		hash := strings.Repeat("0", 64)
		before := full(t, r, h, 20+claimLen(t, SettlementClaim{ID: id.New(), Hash: hash, Generation: 100, ClaimedAt: r.fake.Now().UnixMilli(), Verify: true}))
		awaitRowAtStored(t, r.store, h)
		r.pass(r.fake.Now().UnixMilli())
		r.fake.Advance(2 * heldDebounce)
		r.pass(r.fake.Now().UnixMilli())
		requested := asked(t, r.z)
		writer := &Writer{store: r.store, requests: newVerifyWatch(t)}
		if marked, err := writer.MarkHeld(t.Context(), before.head(), requested, streamOf(t, writer)); marked || !errors.Is(err, contracts.ErrCIRecordBound) {
			t.Fatalf("the hold answered %t, %v, want it refused at the record's bound", marked, err)
		}
		wantRefused(t, r, h, before)
		if _, err := writer.MarkHeld(t.Context(), before.head(), requested, streamOf(t, writer)); err != nil && !errors.Is(err, contracts.ErrCIRecordBound) {
			t.Fatalf("a second hold answered %v", err)
		}
		wantRefused(t, r, h, before)
		awaitRowAtStored(t, r.store, h)
		r.pass(r.fake.Now().UnixMilli())
		if _, waits := waiting(r.z); waits || r.pub.count() != 0 {
			t.Fatalf("the loop still waits for an answer %t and published %d settlements, want neither", waits, r.pub.count())
		}
		if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.Claim != nil || !st.Overflowed {
			t.Fatalf("the record holds the claim %+v and is overflowed %t, want the claim released on an overflowed record", st.Claim, st.Overflowed)
		}
	})

	for i, tc := range []struct {
		name                        string
		claimed, stopped, delivered bool
	}{
		{name: "this listener reclaims", claimed: true},
		{name: "an earlier listener reclaimed"},
		{name: "this listener gives up on", stopped: true},
		{name: "an earlier listener reclaimed and a delivery grows", delivered: true},
	} {
		t.Run("a record with nothing to drop that "+tc.name+" is marked overflowed", func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4964+i)
			r.store.logger = r.logger
			r.record(appRun(h, "seed", 100, "success"))
			pad := func(n int) func(*State) {
				return func(st *State) {
					check := st.Checks["seed"]
					check.URL = strings.Repeat("x", n)
					st.Checks["seed"] = check
					st.Runs, st.RunsWhole, st.Generation = nil, false, 999
				}
			}
			r.put(h, pad(1))
			r.put(h, pad(1+maxRecordBytes-recordLen(t, r.store, h)))
			if size := recordLen(t, r.store, h); size != maxRecordBytes {
				t.Fatalf("the record is %d bytes, want its bound", size)
			}
			r.put(h, func(st *State) {
				switch at := r.fake.Now().Add(-time.Hour).UnixMilli(); {
				case tc.claimed:
					st.Claim = &SettlementClaim{Hash: strings.Repeat("0", 64), Generation: 999, ClaimedAt: at}
				case tc.stopped:
					st.Claim = &SettlementClaim{ID: id.New(), Hash: st.Hash(), Generation: 999, ClaimedAt: at, Verify: true}
				default:
					st.Generation = 1000
				}
			})
			before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			of := before.head()
			if !SettlementReady(before) {
				t.Fatal("the record is not ready to settle, so nothing claims it")
			}
			if tc.stopped {
				claim, now := before.Claim, r.fake.Now().UnixMilli()
				st, stopped, err := r.store.stopVerify(h.key(), 999, claim.Hash, claim.ID, claim.ClaimedAt, now)
				if err != nil || !stopped || st.VerifyRetryAt <= now || recordLen(t, r.store, h) <= maxRecordBytes {
					t.Fatalf("the listener gave up %t, %v, to try again at %d, now %d, on a record of %d bytes; want a later time and a record past its bound", stopped, err, st.VerifyRetryAt, now, recordLen(t, r.store, h))
				}
				r.fake.Advance(time.Duration(st.VerifyRetryAt-now) * time.Millisecond)
			}
			if tc.claimed {
				got, st := r.settle(h), getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if size := recordLen(t, r.store, h); got != 0 || st.Claim != nil || st.Overflowed || size != maxRecordBytes+1 {
					t.Fatalf("the reclaim published %d settlements and left the claim %+v, overflowed %t and %d bytes, want none, no claim and one byte past the bound", got, st.Claim, st.Overflowed, size)
				}
			}
			refusals := 1
			if tc.delivered {
				refusals = 0
				if err := record(r.store, appRun(h, "late", 101, "success")); !errors.Is(err, contracts.ErrCIRecordBound) {
					t.Fatalf("the delivery answered %v, want it refused at the record's bound", err)
				}
			}
			for range 2 {
				if got := r.settle(h); got != 0 {
					t.Fatalf("a head whose claim does not fit its record published %d settlements, want none", got)
				}
				st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if size := recordLen(t, r.store, h); !st.Overflowed || st.head() != of || st.Generation != 1000 || st.Claim != nil || size > maxOverflowedBytes {
					t.Fatalf("the record is overflowed %t, of %v, at generation %d, with the claim %+v and %d bytes; want it overflowed, of its head, at generation 1000, unclaimed, within %d bytes",
						st.Overflowed, st.head(), st.Generation, st.Claim, size, maxOverflowedBytes)
				}
				if lines, failed := strings.Count(r.logs.String(), refusal), strings.Count(r.logs.String(), "checks claim failed"); lines != refusals || failed != refusals {
					t.Fatalf("%d lines name the refusal and %d a failed claim, want %d of each:\n%s", lines, failed, refusals, r.logs.String())
				}
			}
		})
	}

	t.Run("a claim on a record past its bound is released", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4963)
		full(t, r, h, 0)
		claim := SettlementClaim{Hash: strings.Repeat("0", 64), Generation: 7, ClaimedAt: r.fake.Now().UnixMilli()}
		r.put(h, func(st *State) {
			st.Claim = &claim
			st.VerifyStopped = strings.Repeat("1", 64)
		})
		if size := recordLen(t, r.store, h); size <= maxRecordBytes+claimLen(t, claim) {
			t.Fatalf("the record is %d bytes, want it past its bound without the claim too", size)
		}
		if released, err := r.store.ReleaseClaim(h.key(), claim.Generation, claim.ID, claim.ClaimedAt); err != nil || !released {
			t.Fatalf("the release answered %t, %v, want the claim released", released, err)
		}
	})
}
