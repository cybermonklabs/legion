package claudebridge

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// contractAnswer is the answer Dispatch's OpenAPI document gives component, as the contracts
// package holds it (packages/contracts/schemas/dispatch-openapi-v2/components/schemas): every
// member it requires, each the zero of its type, null where it may be null, an enum's first word,
// and set's members in place of those. A member set names that the component does not declare
// fails the test, so a stand-in's answer is a shape of the contract and never hand-written.
func contractAnswer(t *testing.T, component string, set map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "schemas", "dispatch-openapi-v2", "components", "schemas", component+".json"))
	if err != nil {
		t.Fatalf("read the contract's %s: %v", component, err)
	}
	var schema struct {
		Properties map[string]struct {
			Type any   `json:"type"`
			Enum []any `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode the contract's %s: %v", component, err)
	}
	answer := map[string]any{}
	for _, name := range schema.Required {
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
		switch {
		case slices.Contains(types, "null"):
			answer[name] = nil
		case len(property.Enum) > 0:
			answer[name] = property.Enum[0]
		case slices.Contains(types, "integer"):
			answer[name] = 1
		case slices.Contains(types, "boolean"):
			answer[name] = false
		case slices.Contains(types, "string"):
			answer[name] = ""
		default:
			answer[name] = map[string]any{}
		}
	}
	for name, value := range set {
		if _, declared := schema.Properties[name]; !declared {
			t.Fatalf("the contract's %s declares no member %s", component, name)
		}
		answer[name] = value
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// contractDispatch is a stand-in Dispatch for the held reporter: it answers an attempt's held
// report with the contract's AcceptedMessageDelivery and a session's with its SessionHeldResponse,
// and keeps the route and body of each report.
func contractDispatch(t *testing.T) (*http.Client, string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var reports []string
	server, _ := heldDispatch(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reports = append(reports, r.URL.Path+" "+string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v2/agents/") {
			_, _ = w.Write(contractAnswer(t, "SessionHeldResponse", map[string]any{"session_id": "bridge-session"}))
			return
		}
		_, _ = w.Write(contractAnswer(t, "AcceptedMessageDelivery", map[string]any{"message_id": "dispatch-send", "session_id": "bridge-session"}))
	})
	return server.Client(), server.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reports)
	}
}

// heldParityRun is what one run of the frame script left: the journal's records, each with its
// seq and time left out, and how often the bridge wrote each line to Claude Code.
type heldParityRun struct {
	records []JournalRecord
	writes  [2]int
}

// runHeldParity runs the frame script of TestAPersonsSendBehindAnUndecidedFrameIsHeldUntilItsTake's
// first row with held as the bridge's reporter: a frame Claude Code of unknown version ends its step
// on without echoing it, so it is left undecided, and a person's Send marked take_receipts arrives
// behind it, is held, answered undecided, and taken once the frame's step runs; each answer and
// each settled line is required as it comes, so a run whose answers or receipts differ fails there.
func runHeldParity(t *testing.T, held HeldReporter) heldParityRun {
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
	send.undecidedAnswer("send")
	receipts := r.receiptClient("receipts")
	r.release("start")
	r.release("end")
	receipts.receipt(JournalAckSettled, "first", exactUUID, 0)
	receipts.receipt(JournalAckSettled, "send", line["uuid"].(string), 0)
	send.noAnswer()
	uuid := line["uuid"].(string)
	r.waitFor("the Send's take recorded", func() bool { return r.journalHolds(JournalTake, uuid) != nil })
	run := heldParityRun{writes: [2]int{r.writes(exactUUID), r.writes(uuid)}}
	for _, record := range r.journal() {
		record.Seq, record.At = 0, time.Time{}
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
	reporting := runHeldParity(t, reporter)
	silent := runHeldParity(t, NewHeldReporter(HeldReporterConfig{}))
	recordsOf := func(run heldParityRun) string {
		encoded, err := json.Marshal(run.records)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	if got, want := recordsOf(reporting), recordsOf(silent); got != want {
		t.Errorf("the journal with held reports differs from the journal without:\nwith:    %s\nwithout: %s", got, want)
	}
	if reporting.writes != silent.writes {
		t.Errorf("the lines were written to Claude Code %v times with held reports and %v without", reporting.writes, silent.writes)
	}
	_, attempt := guardedSend(t, "send", "dispatch-send", 2, sendScript)
	route := "/api/v2/messages/" + attempt.MessageID + "/deliveries/2/held-reports"
	testHeld := func(body string) bool {
		return slices.ContainsFunc(reports(), func(report string) bool { return report == route+" "+body })
	}
	if !testHeld(`{"actor":{"id":"bridge-session","kind":"session"},"held":true,"reason":"behind_undecided"}`) ||
		!testHeld(`{"actor":{"id":"bridge-session","kind":"session"},"held":false}`) {
		t.Errorf("the reporting run did not hold and clear the Send's attempt; Dispatch got:\n%s", strings.Join(reports(), "\n"))
	}
}
