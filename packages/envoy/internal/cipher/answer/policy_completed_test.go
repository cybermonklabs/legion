package answer_test

import (
	"bytes"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/logtest"
)

const policyRoute = "POST /v1/requests"

// policyStarted is when every answer of these tests starts, in a zone other than the UTC its line
// names it in, startedAt.
var policyStarted = time.Date(2026, time.November, 8, 3, 4, 5, 60, time.FixedZone("CET", 3600))

const startedAt = "2026-11-08T02:04:05.00000006Z"

// answerIDMember is the id the recorder adds to a refusal's body, which differs between any two
// answers.
var answerIDMember = regexp.MustCompile(`,"answer_id":"[0-9a-f]{32}"`)

func (r *rig) policyLines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, record := range r.log.Records() {
		if record.Message != answer.PolicyCompletedMessage {
			continue
		}
		if record.Level != slog.LevelInfo {
			t.Errorf("a completion line is at %v, want INFO", record.Level)
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		lines = append(lines, line)
	}
	return lines
}

func TestTheActionsCollectorDistinguishesBrokerAndUpstreamRateLimits(t *testing.T) {
	logtest.Keep(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	log.SetFlags(0)
	completions := answer.PolicyCompletions{Clock: clocktest.New(policyStarted)}
	refuse := completions.Record(policyRoute, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"broker quota exhausted"}`)
	})
	response := httptest.NewRecorder()
	refuse.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("the broker answered %d, want 429", response.Code)
	}

	const checkCollector = `
import re
import sys

sys.path.insert(0, sys.argv[1])
from actions_refusal_collector import classify_rate_limit_lines, matching_lines

lines = sys.stdin.read().splitlines()
assert len(lines) == 1, f"expected one broker completion line, got {lines!r}"
line, = lines
assert list(matching_lines(line)) == lines, f"collector did not select the broker line: {line!r}"

def classify(text):
    return list(classify_rate_limit_lines([text], set()))

rows = classify(line)
assert not rows, f"collector counted the broker-only refusal: {rows!r}"

upstream = f"{line} gh: API rate limit exceeded (HTTP 403)"
rows = classify(upstream)
assert rows == [("refusals", upstream)], f"collector lost the upstream refusal: {rows!r}"

reordered, swaps = re.subn(r" (outcome=\S+) (code=\S+)", r" \2 \1", line, count=1)
assert swaps == 1, f"could not swap the outcome and code in {line!r}"
rows = classify(reordered)
assert rows == [("refusals", reordered)], f"collector excluded the reordered broker line: {rows!r}"
`
	collectorDir := filepath.Join("..", "..", "..", "..", "..", "scripts", "actions-refusal-reader")
	if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
		collectorDir = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), "scripts", "actions-refusal-reader")
	}
	collector := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-B", "-c", checkCollector, collectorDir)
	collector.Stdin = &logged
	if output, err := collector.CombinedOutput(); err != nil {
		t.Fatalf("the Actions refusal collector failed: %v\n%s", err, output)
	}
}

func TestAPolicyAnswerWritesOneCompletionLine(t *testing.T) {
	const requestID = "request-1"
	const stale = `{"code":"POLICY_STALE","error":"behind"}`
	for _, row := range []struct {
		name          string
		serve         func(w http.ResponseWriter, move func())
		status        int
		outcome, code string
		underInitial  bool
		requestID     string
	}{
		{"an answer that names its request", func(w http.ResponseWriter, _ func()) {
			answer.PolicyAnswerOf(w).NoteRequest(requestID)
			writeJSON(w, http.StatusOK, `{"request_id":"`+requestID+`"}`)
		}, http.StatusOK, "answered", "", true, requestID},
		{"a handler that writes nothing", func(http.ResponseWriter, func()) {}, http.StatusOK, "answered", "", true, ""},
		{"a refusal the policy decided", func(w http.ResponseWriter, _ func()) {
			writeJSON(w, http.StatusForbidden, `{"code":"PROFILE_REFUSED","error":"no"}`)
		}, http.StatusForbidden, "refused", "PROFILE_REFUSED", true, ""},
		{"a stale policy, which decided under no revision", func(w http.ResponseWriter, _ func()) {
			writeJSON(w, http.StatusServiceUnavailable, stale)
		}, http.StatusServiceUnavailable, "refused", "POLICY_STALE", false, ""},
		{"a page, whose code only the recorder holds", func(w http.ResponseWriter, _ func()) {
			answer.FromWriter(w).NoteCode("POLICY_STALE")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "<p>Policy behind</p>")
		}, http.StatusServiceUnavailable, "refused", "POLICY_STALE", false, ""},
		{"a refusal that names no code", func(w http.ResponseWriter, _ func()) {
			writeJSON(w, http.StatusServiceUnavailable, `{"error":"words a caller reads"}`)
		}, http.StatusServiceUnavailable, "refused", "HTTP_503", true, ""},
		{"an upstream's own refusal, carried", func(w http.ResponseWriter, _ func()) {
			answer.FromWriter(w).NoteCarried()
			writeJSON(w, http.StatusNotFound, `{"code":"theirs"}`)
		}, http.StatusNotFound, "answered", "", true, ""},
		{"a policy that moved while the answer was decided", func(w http.ResponseWriter, move func()) {
			move()
			writeJSON(w, http.StatusOK, `{}`)
		}, http.StatusOK, "answered", "", false, ""},
		{"a policy that moved once the answer was written", func(w http.ResponseWriter, move func()) {
			writeJSON(w, http.StatusOK, `{}`)
			move()
		}, http.StatusOK, "answered", "", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			initial := policyrev.Head{Revision: 7, ProfileGeneration: 3}
			head := initial
			clk := clocktest.New(policyStarted)
			started := clk.Now()
			completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1", Head: func() policyrev.Head { return head }, Clock: clk}
			handler := func(w http.ResponseWriter, _ *http.Request) {
				clk.Advance(time.Second)
				answer.PolicyAnswerOf(w).Deciding()
				row.serve(w, func() { head = policyrev.Head{Revision: 8, ProfileGeneration: 4} })
			}
			recorded := newRig(t, completions.Record(policyRoute, handler))
			got := recorded.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
			lines := recorded.policyLines(t)
			if len(lines) != 1 {
				t.Fatalf("policy completion lines = %v, want exactly one", lines)
			}
			line := lines[0]
			if line["route"] != policyRoute || line["outcome"] != row.outcome || line["code"] != row.code {
				t.Errorf("completion classified %v, want %s %q on %q", line, row.outcome, row.code, policyRoute)
			}
			var revision, generation string
			if row.underInitial {
				revision = strconv.FormatInt(initial.Revision, 10)
				generation = strconv.FormatInt(initial.ProfileGeneration, 10)
			}
			if line["policy_revision"] != revision || line["generation"] != generation {
				t.Errorf("deciding revision and generation = %v and %v, want %q and %q", line["policy_revision"], line["generation"], revision, generation)
			}
			if line["started_at"] != started.UTC().Format(time.RFC3339Nano) || line["started_policy_revision"] != strconv.FormatInt(initial.Revision, 10) {
				t.Errorf("completion started at %v under revision %v, want %v under revision %d", line["started_at"], line["started_policy_revision"], started.UTC(), initial.Revision)
			}
			if line["process"] != completions.Process || line["pod"] != completions.Pod {
				t.Errorf("completion identifies process %v and pod %v, want %q and %q", line["process"], line["pod"], completions.Process, completions.Pod)
			}
			if id, present := line["request_id"]; present != (row.requestID != "") || present && id != row.requestID {
				t.Errorf("completion request id = %v (present %t), want %q when nonempty", id, present, row.requestID)
			}
			head = initial
			bare := newRig(t, http.HandlerFunc(handler)).serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
			body, bareBody := answerIDMember.ReplaceAllString(got.Body.String(), ""), answerIDMember.ReplaceAllString(bare.Body.String(), "")
			if got.Code != row.status || got.Code != bare.Code || got.Header().Get("Content-Type") != bare.Header().Get("Content-Type") || body != bareBody {
				t.Errorf("the answer is %d %q, want the %d %q it is without its line", got.Code, body, bare.Code, bareBody)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAPolicyAnswerRefusedBeforeItsHandlerNamesOnlyTheRevisionItStartedUnder(t *testing.T) {
	completions := answer.PolicyCompletions{Clock: clocktest.New(policyStarted),
		Head: func() policyrev.Head { return policyrev.Head{Revision: 7, ProfileGeneration: 3} }}
	r := newRig(t, completions.Record(policyRoute, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"code":"PROOF_INVALID","error":"no"}`)
	}))
	r.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	want := map[string]any{"route": policyRoute, "outcome": "refused", "code": "PROOF_INVALID", "policy_revision": "",
		"generation": "", "process": "", "pod": "", "started_at": startedAt, "started_policy_revision": "7"}
	if lines := r.policyLines(t); len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
		t.Errorf("the lines are %v, want one: %v", lines, want)
	}
}

// A process that has published no revision names none as the one it started under, and the start is
// still a time, read on the real clock.
// If this test fails because it is brittle, delete it.
func TestAPolicyAnswerOfAProcessThatPublishedNothingNamesNoRevision(t *testing.T) {
	r := newRig(t, answer.PolicyCompletions{}.Record(policyRoute, func(w http.ResponseWriter, _ *http.Request) {
		answer.PolicyAnswerOf(w).Deciding()
		writeJSON(w, http.StatusOK, `{}`)
	}))
	before := time.Now()
	r.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	after := time.Now()
	lines := r.policyLines(t)
	if len(lines) != 1 || lines[0]["policy_revision"] != "" || lines[0]["started_policy_revision"] != "" {
		t.Fatalf("the lines are %v, want one that names no revision", lines)
	}
	text, _ := lines[0]["started_at"].(string)
	started, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || started.Before(before) || started.After(after) {
		t.Errorf("started_at is %q (%v), want a time from %v to %v", text, err, before, after)
	}
}

// A handler that panics has answered nobody, and still writes its line, as it is still counted.
// If this test fails because it is brittle, delete it.
func TestAPolicyAnswerWhoseHandlerPanicsWritesItsLine(t *testing.T) {
	r := newRig(t, answer.PolicyCompletions{}.Record(policyRoute, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the server")
			}
		}()
		r.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	}()
	if lines := r.policyLines(t); len(lines) != 1 || lines[0]["outcome"] != "refused" || lines[0]["code"] != "HTTP_500" {
		t.Errorf("the lines are %v, want one refused HTTP_500", lines)
	}
}

// TestTheLinesOfAProcessAreNumberedOverBothPorts: every line of one process takes the next number,
// whichever port writes it, one the broker cut among them, and so does the line of an end that comes
// after its call's completion line. The process's last line says which number was the last, so a check
// can tell that it has read them all.
func TestTheLinesOfAProcessAreNumberedOverBothPorts(t *testing.T) {
	completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1", Numbers: new(atomic.Int64)}
	api := newRig(t, completions.Record(policyRoute, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, `{}`) }))
	proxy := slog.Default()
	api.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	cut := completions.Answer("airlock/call")
	cut.NoteCut("GRANT_NOT_LIVE")
	cut.LogAnswered(proxy)
	api.serve(httptest.NewRequest(http.MethodPost, "/v1/requests", nil))
	if end, want := completions.EndFields(), []any{"process", "process-1", "number", "4"}; !reflect.DeepEqual(end, want) {
		t.Errorf("the line of an end names %v, want %v", end, want)
	}
	completions.LogEnded(slog.Default(), true)

	lines := api.policyLines(t)
	if len(lines) != 3 {
		t.Fatalf("the lines are %v, want three", lines)
	}
	for i, line := range lines {
		if want := strconv.Itoa(i + 1); line["number"] != want {
			t.Errorf("line %d has the number %v, want %s", i+1, line["number"], want)
		}
		if code, isCut := line["cut"]; isCut != (i == 1) || isCut && (code != "GRANT_NOT_LIVE" || line["outcome"] != "answered") {
			t.Errorf("line %d is %v; want the second alone answered and cut GRANT_NOT_LIVE", i+1, line)
		}
	}
	records := api.log.Records()
	last := map[string]any{}
	records[len(records)-1].Attrs(func(a slog.Attr) bool { last[a.Key] = a.Value.Any(); return true })
	want := map[string]any{"process": "process-1", "pod": "broker-1", "last_number": "4", "all_ended": true}
	if records[len(records)-1].Message != answer.PolicyEndedMessage || !reflect.DeepEqual(last, want) {
		t.Errorf("the last line is %q %v, want %q %v", records[len(records)-1].Message, last, answer.PolicyEndedMessage, want)
	}
}

// Every handler notes its answer without asking whether its route writes a line.
// If this test fails because it is brittle, delete it.
func TestAnAnswerThatIsNoPolicyAnswerWritesNoCompletionLine(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a := answer.PolicyAnswerOf(w)
		if a != nil {
			t.Error("a writer Record did not make holds a policy answer")
		}
		a.Deciding()
		a.NoteRequest("request-1")
		a.NoteCut("POLICY_STALE")
		a.Decided()
		a.LogAnswered(slog.Default())
		a.LogRefused(slog.Default(), http.StatusServiceUnavailable, "POLICY_STALE")
		writeJSON(w, http.StatusServiceUnavailable, `{"code":"POLICY_STALE","error":"behind"}`)
	}))
	r.serve(httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if lines := r.policyLines(t); len(lines) != 0 {
		t.Errorf("an answer that is no policy answer wrote %v", lines)
	}
}
