package cistore

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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

func trimmedMarks(t *testing.T, s *Store, h head) map[string]bool {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("kv get: %v", err)
	}
	var wire struct {
		Suites map[string]struct {
			TrimmedAttempt int `json:"trimmed_attempt"`
		} `json:"suites"`
	}
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	marks := map[string]bool{}
	for id, suite := range wire.Suites {
		marks[id] = suite.TrimmedAttempt > 0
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
	GitHubRoute(secret, &heldRoutePublisher{}, s).ServeHTTP(rr, req)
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
		if _, err := s.Record(t.Context(), contracts.CIObservation{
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
	if _, err := s.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: newest, Event: "workflow_dispatch", Path: trimWorkflow, RunID: strconv.Itoa(90000 + suites),
		Attempt: 1, RunStartedAt: trimAt(suites, 0),
	}); err != nil {
		t.Fatalf("record the newest suite's facts: %v", err)
	}
	if _, err := s.RecordSuite(t.Context(), contracts.CIObservation{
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
		t.Fatalf("seed the CI record: %v", err)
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

func TestTrimmingKeepsTheNewestSkippedRunAfterRemovingCopies(t *testing.T) {
	st := State{Checks: map[string]Check{}, Runs: map[string][]Check{}, Suites: map[string]Suite{}, SuiteFacts: map[string]SuiteFacts{}}
	for _, suite := range []string{"10", "11", "12", "13"} {
		st.Suites[suite] = Suite{ID: suite, AppID: contracts.GithubActionsAppID, Status: "completed", CompletedAttempt: 1, LatestRuns: 1}
		st.SuiteFacts[suite] = SuiteFacts{Path: trimWorkflow, Event: "push"}
	}
	suite := st.Suites["10"]
	suite.ObservedAt, suite.CompletedAttempt, suite.LatestRuns = trimAt(4, 3), 2, 1
	st.Suites["10"] = suite
	facts := st.SuiteFacts["10"]
	facts.Attempts = []Attempt{{Number: 1, StartedAt: trimAt(0, 0)}, {Number: 2, StartedAt: trimAt(4, 0)}}
	st.SuiteFacts["10"] = facts
	skipped := func(id checkRunID, suite string, i, attempt int) Check {
		return Check{CheckRunID: id, SuiteID: suite, AppID: contracts.GithubActionsAppID,
			Status: "completed", Conclusion: "skipped", StartedAt: trimAt(i, 1), CompletedAt: trimAt(i, 2), RunAttempt: attempt}
	}
	st.Checks["test"] = skipped(500, "10", 0, 2)
	st.Runs["test"] = []Check{
		skipped(100, "10", 0, 1), skipped(200, "11", 1, 1), skipped(300, "13", 3, 1), skipped(400, "12", 2, 1),
	}

	trimSuperseded(&st, "")
	if st.Suites["12"].TrimmedAttempt != 0 {
		t.Fatal("trimmed run 400, which is the newest skipped run after Dispatch removes copy 500")
	}
	if st.Suites["11"].TrimmedAttempt == 0 {
		t.Fatal("kept suite 11, whose run 200 cannot be selected")
	}
}

func TestTrimmingKeepsRunsWhoseWorkflowPathIsMissing(t *testing.T) {
	st := State{Checks: map[string]Check{}, Runs: map[string][]Check{}, Suites: map[string]Suite{}, SuiteFacts: map[string]SuiteFacts{}}
	for i, id := range []string{"10", "11"} {
		st.Suites[id] = Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 1}
		st.SuiteFacts[id] = SuiteFacts{Event: "push", RunID: id}
		check := Check{CheckRunID: checkRunID(i + 1), SuiteID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success"}
		if i == 0 {
			st.Runs["test"] = []Check{check}
		} else {
			st.Checks["test"] = check
		}
	}
	trimSuperseded(&st, "")
	if st.Suites["10"].TrimmedAttempt != 0 {
		t.Fatal("trimmed one of two suites with no workflow path, which Dispatch treats as distinct workflow files")
	}
}

func TestTrimmingKeepsConflictingSameNameJobsForALaterRerun(t *testing.T) {
	run := func(id checkRunID, suite, conclusion string) Check {
		return Check{CheckRunID: id, SuiteID: suite, AppID: contracts.GithubActionsAppID,
			Status: "completed", Conclusion: conclusion, StartedAt: trimAt(0, 1), CompletedAt: trimAt(0, 2), RunAttempt: 1}
	}
	for _, conclusion := range []string{"success", "failure"} {
		t.Run("second job concludes "+conclusion, func(t *testing.T) {
			st := State{
				Checks: map[string]Check{"test": run(300, "11", "success")},
				Runs:   map[string][]Check{"test": {run(100, "10", "failure"), run(200, "10", conclusion)}},
				Suites: map[string]Suite{
					"10": {ID: "10", AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 2},
					"11": {ID: "11", AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 1},
				},
				SuiteFacts: map[string]SuiteFacts{
					"10": {Path: trimWorkflow, Event: "push", Attempts: []Attempt{{Number: 1, StartedAt: trimAt(0, 0)}}},
					"11": {Path: trimWorkflow, Event: "push"},
				},
			}
			trimSuperseded(&st, "")
			if st.Suites["10"].TrimmedAttempt != 0 {
				t.Fatal("trimmed two runs reported in the same attempt, which a later partial rerun can make ambiguous")
			}
		})
	}
}

func TestManyRerunSuitesFitByTrimmingSupersededAttempts(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	h := head{"example-org", "example-repo", "229", heldCommit}
	const suiteCount = 40
	padding := strings.Repeat("x", 1400)
	for i := range suiteCount {
		suite := trimSuiteID(i)
		_, err := s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", s.marked(byWebhook, func(st *State) bool {
			for attempt := 1; attempt <= 2; attempt++ {
				offset := (attempt - 1) * 4
				applySuiteEvent(st, contracts.SuiteEventObservation{
					SuiteID: suite, Event: "workflow_dispatch", Path: trimWorkflow, RunID: strconv.Itoa(90000 + i),
					Attempt: attempt, RunStartedAt: trimAt(i, offset),
				})
				suiteConclusion := "success"
				for j, name := range trimJobs {
					start, end, conclusion := trimAt(i, 1), trimAt(i, 2), "success"
					if name == "test" {
						if attempt == 1 {
							conclusion, suiteConclusion = "failure", "failure"
						} else {
							start, end = trimAt(i, offset+1), trimAt(i, offset+2)
						}
					}
					id := trimRunID(i*2+attempt-1, j)
					s.applyCheckRun(st, contracts.CIObservation{
						CheckName: name, CheckRunID: id, AppID: contracts.GithubActionsAppID, SuiteID: suite,
						URL:    fmt.Sprintf("https://github.com/%s/%s/actions/runs/%d/job/%d?%s", h.owner, h.repo, 90000+i, id, padding),
						Status: "completed", Conclusion: conclusion, RunAttempt: attempt,
						StartedAt: start, CompletedAt: end, ObservedAt: end,
					})
				}
				s.applySuite(st, contracts.CIObservation{
					SuiteID: suite, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: suiteConclusion,
					ObservedAt: trimAt(i, offset+3), SuiteLatestRuns: len(trimJobs),
				})
			}
			return true
		}))
		if err != nil {
			t.Fatalf("record suite %d with a failed-job rerun: %v", i, err)
		}
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if st.Overflowed || len(st.Suites) != suiteCount || !SettlementReady(st) {
		t.Fatalf("record overflowed=%t, suites=%d, gaps=%v, want %d suites and a record ready to settle",
			st.Overflowed, len(st.Suites), suiteGaps(st, ""), suiteCount)
	}
	if got := st.Suites[trimSuiteID(0)]; got.TrimmedAttempt != 2 {
		t.Fatalf("oldest superseded suite = %+v, want its second attempt trimmed", got)
	}
	if size := recordLen(t, s, h); size > maxRecordBytes {
		t.Fatalf("stored record is %d bytes, past its %d-byte bound", size, maxRecordBytes)
	}
}

func TestATrimmedSuiteCannotCoverMissingRunsOfALaterAttempt(t *testing.T) {
	const suite = "10"
	st := State{
		Checks: map[string]Check{"test": {CheckRunID: 3, SuiteID: suite, AppID: contracts.GithubActionsAppID,
			Status: "completed", Conclusion: "success", RunAttempt: 2}},
		Suites: map[string]Suite{suite: {ID: suite, AppID: contracts.GithubActionsAppID, Status: "completed",
			ObservedAt: trimAt(1, 2), CompletedAttempt: 1, LatestRuns: 2, TrimmedAttempt: 1}},
		SuiteFacts: map[string]SuiteFacts{suite: {Path: trimWorkflow, Event: "push",
			Attempts: []Attempt{{Number: 1, StartedAt: trimAt(0, 0)}, {Number: 2, StartedAt: trimAt(1, 0)}}}},
	}
	gaps := suiteGaps(st, "")
	if len(gaps) != 1 || gaps[0] != (suiteGap{suite: suite, reason: heldSuiteShort, attempt: 2}) {
		t.Fatalf("suite gaps = %+v, want suite %s short of attempt 2's runs", gaps, suite)
	}
}

func TestALargerCompletionCountInvalidatesATrimmedSuitesCoverage(t *testing.T) {
	const id = "10"
	s := &Store{clock: standingFake()}
	st := State{Suites: map[string]Suite{id: {ID: id, AppID: contracts.GithubActionsAppID, Status: "completed",
		Conclusion: "success", ObservedAt: trimAt(0, 2), LatestRuns: 1, CompletedAttempt: 1, TrimmedAttempt: 1, TrimmedThrough: 100}}}
	s.applySuite(&st, contracts.CIObservation{SuiteID: id, AppID: contracts.GithubActionsAppID, Status: "completed",
		Conclusion: "success", ObservedAt: trimAt(0, 3), SuiteLatestRuns: 2})
	if got := st.Suites[id]; got.TrimmedAttempt != 0 || got.TrimmedThrough != 0 || got.LatestRuns != 2 {
		t.Fatalf("suite after a completion naming two runs = %+v, want it untrimmed and expecting two runs", got)
	}
}

func TestMergingSameTimeCompletionsKeepsTheLaterAttempt(t *testing.T) {
	const id = "10"
	before := Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: trimAt(0, 2), LatestRuns: 3, CompletedAttempt: 1, TrimmedAttempt: 1}
	after := before
	after.LatestRuns, after.CompletedAttempt, after.TrimmedAttempt = 2, 2, 0
	merged := MergeStates(State{Suites: map[string]Suite{id: before}}, State{Suites: map[string]Suite{id: after}})
	if got := merged.Suites[id]; got != after {
		t.Fatalf("merged same-time completions into %+v, want %+v", got, after)
	}
}

func TestMergingTheSameCompletionKeepsItsTrimmedCoverage(t *testing.T) {
	const id = "10"
	trimmed := Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: trimAt(0, 2), LatestRuns: 2, CompletedAttempt: 1, TrimmedAttempt: 1, TrimmedThrough: 100}
	relisted := trimmed
	relisted.NoPullRequest, relisted.TrimmedAttempt, relisted.TrimmedThrough = true, 0, 0
	a, b := State{Suites: map[string]Suite{id: trimmed}}, State{Suites: map[string]Suite{id: relisted}}
	for _, states := range [][]State{{a, b}, {b, a}} {
		if got := MergeStates(states...).Suites[id]; !got.NoPullRequest || got.TrimmedAttempt != 1 || got.TrimmedThrough != 100 {
			t.Fatalf("merged completion = %+v, want the relisted suite with attempt 1 trimmed through run 100", got)
		}
	}
}

func TestMergingAHigherSuiteCountDoesNotRestoreTrimmedCoverage(t *testing.T) {
	const id = "10"
	trimmed := Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		ObservedAt: trimAt(0, 2), LatestRuns: 2, CompletedAttempt: 1, TrimmedAttempt: 1, TrimmedThrough: 100, NoPullRequest: true}
	corrected := trimmed
	corrected.LatestRuns, corrected.NoPullRequest, corrected.TrimmedAttempt, corrected.TrimmedThrough = 3, false, 0, 0
	a, b := State{Suites: map[string]Suite{id: trimmed}}, State{Suites: map[string]Suite{id: corrected}}
	for _, states := range [][]State{{a, b}, {b, a}} {
		if got := MergeStates(states...).Suites[id]; got != corrected {
			t.Fatalf("merged completion = %+v, want the corrected count and no trim coverage: %+v", got, corrected)
		}
	}
}

func TestARefusedOptionalWriteDoesNotReportAnUnstoredTrim(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn, WithClock(stampsOn(t, standingFake())))
	var logs logtest.Buffer
	s.logger = logging.NewWithWriter("test", &logs)
	h := head{"example-org", "example-repo", "225", heldCommit}
	recordTrimSuite(t, s, h, 0)
	recordTrimSuite(t, s, h, 1)

	before := recordLen(t, s, h)
	changed, err := s.recordStatus(t.Context(), contracts.StatusObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Context: "deploy", State: "success", Description: strings.Repeat("x", maxRecordBytes),
	})
	if changed || err != nil || recordLen(t, s, h) != before {
		t.Fatalf("oversize status changed=%t, error=%v, want no change to the record and no error", changed, err)
	}
	if strings.Contains(logs.String(), "ci record trimmed the runs of superseded check suites") {
		t.Fatalf("the log reports trimming for a write that did not change the record:\n%s", logs.String())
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
	}{
		{name: "current", whole: true},
		{name: "legacy with run history", history: true},
		{name: "legacy without run history"},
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
				limit += len(`,"overflowed":true`)
			}
			if size := recordLen(t, s, h); size > limit {
				t.Fatalf("overflow marker write is %d bytes, past its %d-byte bound", size, limit)
			}
			got := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if !got.Overflowed || got.head() != st.head() || got.Claim == nil || *got.Claim != *st.Claim ||
				got.VerifiedRev != st.VerifiedRev || got.SettledHash != st.SettledHash || got.Checks["test"] != st.Checks["test"] {
				t.Fatal("overflow marker did not preserve the head, current check, and verification state")
			}
			if len(got.Runs)+len(got.JobAttempts)+len(got.DroppedRuns) != 0 {
				t.Fatal("the overflow marker retained run history to the point that it could exceed the bound")
			}
			_, err = s.Record(t.Context(), contracts.CIObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
				CheckName: "test", CheckRunID: 1, Status: "completed", Conclusion: "success",
				ObservedAt: trimAt(0, 3), URL: "https://example.org/checks/1",
			})
			if !errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("a write that would otherwise fit an overflowed record answered %v, want a refusal", err)
			}
		})
	}
}

func TestAWholeReadCanRepairRunsThatTheTrimRejectsAsWebhookRedeliveries(t *testing.T) {
	s := &Store{clock: standingFake()}
	run := func(id checkRunID, suite string) Check {
		return Check{CheckRunID: id, SuiteID: suite, AppID: contracts.GithubActionsAppID,
			Status: "completed", Conclusion: "success"}
	}
	st := State{
		RunsWhole: true,
		Checks:    map[string]Check{"test": run(200, "11")},
		Runs:      map[string][]Check{"test": {run(100, "10")}},
		Suites: map[string]Suite{
			"10": {ID: "10", AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 1},
			"11": {ID: "11", AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 1},
		},
		SuiteFacts: map[string]SuiteFacts{
			"10": {Path: trimWorkflow, Event: "push"},
			"11": {Path: trimWorkflow, Event: "push"},
		},
	}
	trimSuperseded(&st, "")
	if st.Suites["10"].TrimmedAttempt == 0 {
		t.Fatal("fixture: suite 10 was not trimmed")
	}
	data, err := encodeRecord(&st)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	old := contracts.CIObservation{CheckName: "test", CheckRunID: 100, AppID: contracts.GithubActionsAppID, SuiteID: "10", Status: "in_progress"}
	if applied, _ := s.applyCheckRun(&st, old); applied {
		t.Fatal("a delayed in-progress observation restored a trimmed run")
	}
	old.Status, old.Conclusion = "completed", "success"
	missing := old
	missing.CheckName, missing.CheckRunID = "conditional", 90
	if !s.wholeListing([]contracts.CIObservation{old, missing})(&st) || st.Checks["conditional"].CheckRunID != 90 {
		t.Fatal("a whole listing failed to add a previously unseen run below the trim watermark")
	}
	newRun := old
	newRun.CheckRunID, newRun.RunAttempt = 300, 2
	if applied, _ := s.applyCheckRun(&st, newRun); !applied || st.Checks["test"].CheckRunID != 300 {
		t.Fatal("a new run of the trimmed suite did not get recorded")
	}
}

func TestATrimRequiresAStoredRunThatCanBeSuperseded(t *testing.T) {
	st := State{
		Suites:      map[string]Suite{"10": {ID: "10", AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: 1}},
		SuiteFacts:  map[string]SuiteFacts{"10": {Path: trimWorkflow, Event: "push"}},
		DroppedRuns: map[string][]checkRunID{"10": {100}},
	}
	trimSuperseded(&st, "")
	if st.Suites["10"].TrimmedAttempt != 0 || len(st.DroppedRuns["10"]) != 1 {
		t.Fatal("a suite with only a note for run 100 counted as trimmed without a superseding run")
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
	body := checkRunBody(t, h, "test", 2, 4242, 0, "https://example.org/"+strings.Repeat("x", 1200), trimAt(0, 2))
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

func TestRedeliveredNotesCannotRestoreTrimmedRunEvidence(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "231", heldCommit}
	st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Suites:     map[string]Suite{"10": {ID: "10", TrimmedAttempt: 2, TrimmedThrough: 100}},
		SuiteFacts: map[string]SuiteFacts{"10": {RunID: "60"}, "11": {RunID: "61"}},
	}
	raw, err := encodeRecord(&st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.kv().Put(h.key(), raw); err != nil {
		t.Fatal(err)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.Suites["10"].TrimmedThrough == 100 })

	for _, job := range []contracts.JobAttempt{
		{RunID: "60", JobID: 100},
		{RunID: "60", JobID: 101},
		{RunID: "61", JobID: 99},
	} {
		job.Owner, job.Repo, job.SHA, job.Attempt = h.owner, h.repo, h.sha, 2
		if _, err := s.NoteJobAttempt(t.Context(), job); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint64{100, 101} {
		o := droppedRun(h, h.number, id)
		o.SuiteID = "10"
		if _, err := s.NoteDroppedRun(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uint64{98, 102} {
		o := droppedRun(h, h.number, id)
		o.SuiteID = "10"
		if _, err := s.NoteDroppedRun(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if _, err := s.NoteJobAttempt(t.Context(), contracts.JobAttempt{
			Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: o.SuiteID, JobID: id, Attempt: 2,
		}); err != nil {
			t.Fatal(err)
		}
	}
	st = getState(t, s, h.owner, h.repo, h.number, h.sha)
	if st.JobAttempts[100] != 0 || st.JobAttempts[101] != 2 || st.JobAttempts[99] != 2 ||
		st.JobAttempts[98] != 0 || st.JobAttempts[102] != 2 {
		t.Fatalf("stored job attempts = %+v, want only the newer jobs, by workflow run or by a repair's suite, and the job from another workflow run", st.JobAttempts)
	}
	if got := st.DroppedRuns["10"]; !slices.Equal(got, []checkRunID{101, 102}) {
		t.Fatalf("stored dropped runs = %v, want only the newer runs 101 and 102", got)
	}
}

func droppedRun(h head, number string, id uint64) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: number, SHA: h.sha, AppID: contracts.GithubActionsAppID,
		CheckName: "tester", CheckRunID: id, SuiteID: "9000", Status: "completed", Conclusion: "success"}
}
