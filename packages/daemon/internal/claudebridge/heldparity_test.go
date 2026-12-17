package claudebridge

import (
	"encoding/json"
	"io"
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

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// contractInstant is every date-time of a stand-in's answer.
const contractInstant = "2026-01-01T00:00:00Z"

// contractAnswer is the answer Dispatch's OpenAPI document gives component, as the contracts
// package holds it (packages/contracts/schemas/dispatch-openapi-v2/components/schemas): every
// member it requires, each the zero of its type, null where it may be null, an enum's first word,
// contractInstant for a date-time, and set's members in place of those. A member set names that
// the component does not declare, or a required member that set leaves out and that has no zero,
// one that names another component, fails the test and gives nil, so a stand-in's answer is a
// shape of the contract and never hand-written. It fails with Errorf, since a stand-in's handler
// calls it off the test's goroutine.
func contractAnswer(t *testing.T, component string, set map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "schemas", "dispatch-openapi-v2", "components", "schemas", component+".json"))
	if err != nil {
		t.Errorf("read the contract's %s: %v", component, err)
		return nil
	}
	var schema struct {
		Properties map[string]struct {
			Type   any    `json:"type"`
			Enum   []any  `json:"enum"`
			Format string `json:"format"`
			AnyOf  []struct {
				Type any `json:"type"`
			} `json:"anyOf"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Errorf("decode the contract's %s: %v", component, err)
		return nil
	}
	answer := map[string]any{}
	for _, name := range schema.Required {
		if _, given := set[name]; given {
			continue
		}
		property := schema.Properties[name]
		var types []string
		switch kind := property.Type.(type) {
		case string:
			types = []string{kind}
		case []any:
			for _, k := range kind {
				if s, ok := k.(string); ok {
					types = append(types, s)
				}
			}
		}
		for _, option := range property.AnyOf {
			if option.Type == "null" {
				types = append(types, "null")
			}
		}
		switch {
		case slices.Contains(types, "null"):
			answer[name] = nil
		case len(property.Enum) > 0:
			answer[name] = property.Enum[0]
		case slices.Contains(types, "integer"):
			answer[name] = 1
		case slices.Contains(types, "boolean"):
			answer[name] = false
		case slices.Contains(types, "string") && property.Format == "date-time":
			answer[name] = contractInstant
		case slices.Contains(types, "string"):
			answer[name] = ""
		case slices.Contains(types, "array"):
			answer[name] = []any{}
		case slices.Contains(types, "object"):
			answer[name] = map[string]any{}
		default:
			t.Errorf("the contract's %s requires member %s, which has no zero: the stand-in must give it", component, name)
			return nil
		}
	}
	for name, value := range set {
		if _, declared := schema.Properties[name]; !declared {
			t.Errorf("the contract's %s declares no member %s", component, name)
			return nil
		}
		answer[name] = value
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Errorf("encode the stand-in's %s: %v", component, err)
		return nil
	}
	return encoded
}

// contractDispatch is a stand-in Dispatch for the held reporter: it answers each route the
// reporter calls with the component Dispatch's OpenAPI document names for that route's answer, an
// attempt's held report with AcceptedMessageDelivery, a session's with SessionHeldResponse and a
// read of a message with MessageReadV2, whose one attempt the session accepted and nothing
// settled, as Dispatch holds the attempt of each line a plugin accepted. It keeps the method,
// route and body of each request, and fails the test on a route it has no answer for.
func contractDispatch(t *testing.T) (*http.Client, string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	answer := func(w http.ResponseWriter, encoded []byte) {
		if encoded == nil {
			http.Error(w, "the stand-in has no answer of the contract", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}
	routes := http.NewServeMux()
	routes.HandleFunc("POST /api/v2/agents/{session}/held-reports", func(w http.ResponseWriter, r *http.Request) {
		answer(w, contractAnswer(t, "SessionHeldResponse", map[string]any{"session_id": r.PathValue("session")}))
	})
	routes.HandleFunc("POST /api/v2/messages/{message}/deliveries/{attempt}/held-reports", func(w http.ResponseWriter, r *http.Request) {
		attempt, err := strconv.Atoi(r.PathValue("attempt"))
		if err != nil {
			t.Errorf("the held report %s names no attempt: %v", r.URL.Path, err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer(w, contractAnswer(t, "AcceptedMessageDelivery", map[string]any{
			"message_id": r.PathValue("message"), "attempt": attempt, "session_id": "bridge-session", "accepted_at": contractInstant,
		}))
	})
	routes.HandleFunc("GET /api/v2/messages/{message}", func(w http.ResponseWriter, r *http.Request) {
		delivery := contractAnswer(t, "MessageDelivery", map[string]any{
			"message_id": r.PathValue("message"), "attempt": 1, "session_id": "bridge-session", "state": "sent", "accepted_at": contractInstant,
		})
		if delivery == nil {
			answer(w, nil)
			return
		}
		answer(w, contractAnswer(t, "MessageReadV2", map[string]any{
			"id": r.PathValue("message"), "author": map[string]any{"kind": "user", "id": "person"}, "deliveries": []json.RawMessage{delivery},
		}))
	})
	routes.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the stand-in Dispatch has no answer for %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s %s: %v", r.Method, r.URL.Path, err)
		}
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(body))
		mu.Unlock()
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.Client(), server.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

// heldParityRun is what one run of the frame script left: the journal's records, each with its
// seq and time left out, and how often the bridge wrote each line to Claude Code.
type heldParityRun struct {
	records []JournalRecord
	writes  [2]int
}

// runOrdinal is name's place, from 1, in the order seen first met each name, and 0 for the zero.
func runOrdinal[T comparable](seen map[T]int, name T) int {
	var none T
	if name == none {
		return 0
	}
	if _, ok := seen[name]; !ok {
		seen[name] = len(seen) + 1
	}
	return seen[name]
}

// runHeldParity runs the frame script of TestAPersonsSendBehindAnUndecidedFrameIsHeldUntilItsTake's
// first row with held as the bridge's reporter, name naming the run in its failures: a frame Claude
// Code of unknown version ends its step on without echoing it, so it is left undecided, and a
// person's Send marked take_receipts arrives behind it, is held, answered undecided, and taken once
// the frame's step runs; each answer and each settled line is required as it comes, so a run whose
// answers or receipts differ fails there. Each run starts a Claude Code and a capture of its own,
// so a record names its process and its capture by the order in which the run first named each: a
// record that names none, or another than the run's others, still differs.
func runHeldParity(t *testing.T, name string, held HeldReporter) heldParityRun {
	t.Helper()
	files := &journalFiles{}
	r := quietRig(t, &stopClock{}, func(cfg *Config) { cfg.journalFile, cfg.Held = files.open, held })
	t.Cleanup(func() { freeHeldSyncs(files) })
	first := r.dialInbox()
	first.writeLine(marked("first", exactUUID, quietFirstScript))
	line, _ := guardedSend(t, "send", "dispatch-send", 2, sendScript)
	send := r.dialInbox()
	r.release("ends")
	r.logged("Envoy delivery first is undecided")
	send.writeLine(line)
	r.logged("Envoy delivery send waits behind an input Claude Code has not decided")
	// The undecided answer waits for one journal append alone (saveBehind), which receiptWait
	// bounds as it bounds a receipt, so a bridge that never answers fails here, not at the test
	// binary's deadline.
	got, answered := send.answerWithin(receiptWait)
	if !answered {
		t.Fatalf("the %s run never answered the Send undecided within %s", name, receiptWait)
	}
	if got.ID != "send" || got.OK || got.Code != codeUndecided {
		t.Fatalf("the %s run answered the Send %+v, want it answered %s", name, got, codeUndecided)
	}
	receipts := r.receiptClient("receipts")
	r.release("start")
	r.release("end")
	receipts.receipt(JournalAckSettled, "first", exactUUID, 0)
	receipts.receipt(JournalAckSettled, "send", line["uuid"].(string), 0)
	send.noAnswer()
	uuid := line["uuid"].(string)
	r.waitFor("the Send's take recorded", func() bool { return r.journalHolds(JournalTake, uuid) != nil })
	run := heldParityRun{writes: [2]int{r.writes(exactUUID), r.writes(uuid)}}
	pids, starts, captures := map[int]int{}, map[string]int{}, map[string]int{}
	for _, record := range r.journal() {
		record.Seq, record.At = 0, time.Time{}
		record.ClaudePID = runOrdinal(pids, record.ClaudePID)
		if n := runOrdinal(starts, record.ClaudeStart); n != 0 {
			record.ClaudeStart = strconv.Itoa(n)
		}
		if n := runOrdinal(captures, record.CaptureID); n != 0 {
			record.CaptureID = strconv.Itoa(n)
		}
		run.records = append(run.records, record)
	}
	return run
}

// M1's bridge arm: one frame script runs with a reporter that sends every held report to a
// stand-in Dispatch whose answers are the contract's shapes, and with the no-op reporter a pane
// without Dispatch gets (TestHeldReporterOfAPaneWithoutDispatchIsANoOp). The journal's decisions,
// the inbox's answers, the queue's order, the replays and the acknowledgements are the same: the
// answers and receipts are required step by step in both runs, and the journal's records and the
// writes of each line to Claude Code are compared whole. The reporting run did report: the Send's
// attempt held behind_undecided, then cleared.
func TestHeldReportsChangeNoBridgeDecision(t *testing.T) {
	client, url, reports := contractDispatch(t)
	reporter := NewHeldReporter(HeldReporterConfig{DispatchURL: url, SessionID: "bridge-session", HTTP: client})
	t.Cleanup(func() { reporter.Close(heldBoundPassed()) })
	reporting := runHeldParity(t, "reporting", reporter)
	silent := runHeldParity(t, "silent", NewHeldReporter(HeldReporterConfig{}))
	recordOf := func(run heldParityRun, i int) string {
		if i >= len(run.records) {
			return "none"
		}
		encoded, err := json.Marshal(run.records[i])
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	for i := range max(len(reporting.records), len(silent.records)) {
		if got, want := recordOf(reporting, i), recordOf(silent, i); got != want {
			t.Errorf("the journal with held reports differs from the journal without at record %d of %d and %d:\nwith:    %s\nwithout: %s",
				i, len(reporting.records), len(silent.records), got, want)
			break
		}
	}
	if reporting.writes != silent.writes {
		t.Errorf("the lines were written to Claude Code %v times with held reports and %v without", reporting.writes, silent.writes)
	}
	_, attempt := guardedSend(t, "send", "dispatch-send", 2, sendScript)
	route := "POST /api/v2/messages/" + attempt.MessageID + "/deliveries/" + strconv.Itoa(attempt.Attempt) + "/held-reports "
	hold := route + `{"actor":{"id":"bridge-session","kind":"session"},"held":true,"reason":"behind_undecided"}`
	cleared := route + `{"actor":{"id":"bridge-session","kind":"session"},"held":false}`
	// The reporter posts off the bridge's loop, so a report may still be on its way as the run ends.
	testwait.Until(t, "the reporting run's hold of the Send's attempt and then its clear at Dispatch", func() (string, bool) {
		got := reports()
		at := slices.Index(got, hold)
		return strings.Join(got, "\n"), at >= 0 && slices.Contains(got[at+1:], cleared)
	})
}
