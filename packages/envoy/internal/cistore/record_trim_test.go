package cistore

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

const trimWorkflow = ".github/workflows/platform-checks.yml"

var trimJobs = []string{"plan", "build", "test", "lint", "package", "report"}

func trimSuiteID(i int) string { return strconv.Itoa(70000 + i) }

func trimRunID(i, j int) uint64 { return uint64(1_000_000 + i*len(trimJobs) + j) }

func trimAt(i, minutes int) string {
	return time.Date(2026, 12, 28, 15, 54, 0, 0, time.UTC).Add(time.Duration(i*10+minutes) * time.Minute).Format(time.RFC3339)
}

func trimURL(h head, i, j, pad int) string {
	return fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d?%s", h.owner, h.repo, 90000+i, trimRunID(i, j), strings.Repeat("x", pad))
}

// recordTrimSuite writes one workflow_dispatch run of the workflow, as one write: its six jobs'
// check runs, its workflow_run facts and its completed check suite, as their deliveries would.
func recordTrimSuite(t *testing.T, s *Store, h head, i int) {
	t.Helper()
	suite := trimSuiteID(i)
	if _, err := s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", s.marked(byWebhook, func(st *State) bool {
		for j, name := range trimJobs {
			s.applyCheckRun(st, contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
				CheckName: name, CheckRunID: trimRunID(i, j), AppID: contracts.GithubActionsAppID, SuiteID: suite,
				URL: trimURL(h, i, j, 1400), Status: "completed", Conclusion: "success",
				StartedAt: trimAt(i, 1), CompletedAt: trimAt(i, 2), ObservedAt: trimAt(i, 2),
			})
		}
		applySuiteEvent(st, contracts.SuiteEventObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			SuiteID: suite, Event: "workflow_dispatch", Path: trimWorkflow, RunID: strconv.Itoa(90000 + i),
			Attempt: 1, RunStartedAt: trimAt(i, 0),
		})
		s.applySuite(st, contracts.CIObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			SuiteID: suite, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
			ObservedAt: trimAt(i, 3), SuiteLatestRuns: len(trimJobs),
		})
		return true
	})); err != nil {
		t.Fatalf("record workflow run %d: %v", i, err)
	}
}

func recordLen(t *testing.T, s *Store, h head) int {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	return len(entry.Value())
}

// trimmedMarks reads each suite's trimmed mark from the stored record's JSON, the field a reader
// in another package reads.
func trimmedMarks(t *testing.T, s *Store, h head) map[string]bool {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	var wire struct {
		Suites map[string]struct {
			Trimmed bool `json:"trimmed"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	marks := map[string]bool{}
	for id, suite := range wire.Suites {
		marks[id] = suite.Trimmed
	}
	return marks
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

// deliveryMutation is the write the webhook route asks of the store for the check_run delivery
// body: Record's own mutation of the observation GitHubHandler maps the body to.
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
	return identified(o.Repository, s.marked(byWebhook, func(st *State) bool { return s.applyCheckRun(st, o) }))
}

// sealedLen is the length of the record write would seal if it applied mutate to the stored
// record and nothing else: the generation bump of sealRecord included, its bounds left out.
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
	buf, err := encodeRecord(&st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	return len(buf)
}

func postCheckRun(t *testing.T, s *Store, body []byte) int {
	t.Helper()
	const secret = "s"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", "d-trim-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	req.Header.Set("X-GitHub-Event", "check_run")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rr := httptest.NewRecorder()
	webhook.GitHubHandler(secret, "@legion", "", &heldRoutePublisher{}, s, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)).ServeHTTP(rr, req)
	return rr.Code
}

// A head whose workflow is dispatched again and again holds every run of each job in its record
// (State.Runs). The check_run delivery that takes the record one byte past its bound is stored:
// the record drops the runs of the workflow runs a later run of the same workflow superseded,
// keeps each such suite with its facts and marks it trimmed, and the head still settles.
func TestADeliveryThatTakesALargeHeadsRecordOneBytePastItsBoundIsStored(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "223", heldCommit}

	suites := 0
	for ; suites == 0 || recordLen(t, s, h) < maxRecordBytes-32<<10; suites++ {
		recordTrimSuite(t, s, h, suites)
	}
	if suites < 3 {
		t.Fatalf("the record reached its fill after %d workflow runs, want at least three so two are superseded", suites)
	}

	final := func(pad int) []byte {
		return checkRunBody(t, h, trimJobs[0], trimRunID(suites, 0), 15368, 70000+suites, trimURL(h, suites, 0, pad), trimAt(suites, 2))
	}
	need := func() int { return maxRecordBytes + 1 - sealedLen(t, s, h, deliveryMutation(t, s, final(0))) }
	padName := func(p int) string { return fmt.Sprintf("deploy-%02d", p) }
	pads := 0
	for gap := need(); gap > 1500; gap = need() {
		if err := s.Record(t.Context(), contracts.CIObservation{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
			CheckName: padName(pads), CheckRunID: uint64(5_000_000 + pads), AppID: "4242",
			URL:    fmt.Sprintf("https://example-host/deploys/%d?%s", pads, strings.Repeat("y", min(1500, max(0, gap-1200)))),
			Status: "completed", Conclusion: "success", ObservedAt: trimAt(suites, 1),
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
	if got := st.Checks[trimJobs[0]].CheckRunID; got != checkRunID(trimRunID(suites, 0)) {
		t.Fatalf("the record's %s check is run %d, want the delivered run %d", trimJobs[0], got, trimRunID(suites, 0))
	}
	held := map[string]int{}
	for _, check := range st.Checks {
		held[check.SuiteID]++
	}
	for _, runs := range st.Runs {
		for _, run := range runs {
			held[run.SuiteID]++
		}
	}
	marks := trimmedMarks(t, s, h)
	for i := range suites - 1 {
		id := trimSuiteID(i)
		suite, kept := st.Suites[id]
		if !kept || suite.Status != "completed" || !st.SuiteFacts[id].Known() {
			t.Fatalf("superseded suite %s is %+v with facts %+v, want it kept, completed, with its facts", id, suite, st.SuiteFacts[id])
		}
		if !marks[id] || held[id] != 0 {
			t.Fatalf("superseded suite %s holds %d runs and is marked trimmed %t, want no run and the mark", id, held[id], marks[id])
		}
	}
	if last := trimSuiteID(suites - 1); marks[last] || held[last] != len(trimJobs) {
		t.Fatalf("the newest completed suite %s holds %d runs and is marked trimmed %t, want all %d and no mark", last, held[last], marks[last], len(trimJobs))
	}
	if newest := trimSuiteID(suites); held[newest] != 1 {
		t.Fatalf("the delivered run's suite %s holds %d runs, want the delivered one", newest, held[newest])
	}
	for p := range pads {
		if _, kept := st.Checks[padName(p)]; !kept {
			t.Fatalf("the record dropped check %s, which no later run superseded", padName(p))
		}
	}

	newest := trimSuiteID(suites)
	if err := s.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: newest, Event: "workflow_dispatch", Path: trimWorkflow, RunID: strconv.Itoa(90000 + suites),
		Attempt: 1, RunStartedAt: trimAt(suites, 0),
	}); err != nil {
		t.Fatalf("record the newest suite's facts: %v", err)
	}
	if err := s.RecordSuite(t.Context(), contracts.CIObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: newest, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: trimAt(suites, 3), SuiteLatestRuns: 1,
	}); err != nil {
		t.Fatalf("record the newest suite's completion: %v", err)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !SettlementReady(st) {
		t.Fatalf("the trimmed record is not ready to settle: gaps %+v", suiteGaps(st, ""))
	}
}

// A record that holds nothing a later run superseded cannot be trimmed. The delivery that would
// take it past its bound is answered 200, as no redelivery of it could fit either: the record
// keeps the mark that it is overflowed, which Dispatch reads, and leaves the run out.
func TestADeliveryPastTheBoundOfARecordWithNothingToTrimIsAnsweredAndMarksItOverflowed(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "224", heldCommit}

	if err := recordBigCheck(s, h, 0); err != nil {
		t.Fatalf("record check 0: %v", err)
	}
	next := fillChecks(t, s, h, 1, 0)
	body := checkRunBody(t, h, bigCheckName(next), uint64(1000+next), 4242, 0,
		fmt.Sprintf("https://github.com/%s/%s/runs/%d", h.owner, h.repo, 1000+next), "2026-11-17T05:00:00Z")
	if size := sealedLen(t, s, h, deliveryMutation(t, s, body)); size <= maxRecordBytes {
		t.Fatalf("the delivery takes the record to %d bytes, want past its %d-byte bound", size, maxRecordBytes)
	}

	if code := postCheckRun(t, s, body); code != http.StatusOK {
		t.Fatalf("the delivery past the bound of a record with nothing to trim was answered %d, want 200", code)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !st.Overflowed {
		t.Fatal("the record is not marked overflowed")
	}
	if _, held := st.Checks[bigCheckName(next)]; held {
		t.Fatal("the record holds the run past its bound")
	}
}
