package claudebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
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

// contractDocuments is where the contracts package holds Dispatch's OpenAPI documents, one
// directory each, dispatch-openapi for /api/v1 and dispatch-openapi-v2 for /api/v2, with an entry
// for each path and for each component.
var contractDocuments = filepath.Join("..", "..", "..", "contracts", "schemas")

// contractV1 and contractV2 are the directories of Dispatch's two OpenAPI documents.
var (
	contractV1 = filepath.Join(contractDocuments, "dispatch-openapi")
	contractV2 = filepath.Join(contractDocuments, "dispatch-openapi-v2")
)

// contractComponent is component of the OpenAPI document in dir, or nil where it holds none, which
// fails the test with Errorf, since a stand-in's handler calls it off the test's goroutine.
func contractComponent(t *testing.T, dir, component string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "components", "schemas", component+".json"))
	if err != nil {
		t.Errorf("read the contract's %s: %v", component, err)
		return nil
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Errorf("decode the contract's %s: %v", component, err)
		return nil
	}
	return schema
}

// contractAnswer is the answer Dispatch's OpenAPI document in dir gives component: every member
// it requires, each the zero of its type, null where it may be null, an enum's first word,
// contractInstant for a date-time, and set's members in place of those. A member set names that
// the component does not declare, or a required member that set leaves out and that has no zero,
// one that names another component, fails the test and gives nil, so a stand-in's answer is a
// shape of the contract and never hand-written. It fails with Errorf, since a stand-in's handler
// calls it off the test's goroutine.
func contractAnswer(t *testing.T, dir, component string, set map[string]any) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "components", "schemas", component+".json"))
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

// contractRoute is the operation of Dispatch's OpenAPI documents that serves method on path: the
// document's directory, the values of the path's parameters by their names, the operation's
// input, its answers by status, and the codes of its refusals with their statuses.
type contractRoute struct {
	dir         string
	params      map[string]string
	RequestBody struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"responses"`
	RefusalCodes map[string]any `json:"x-refusal-codes"`
}

// routeOf is the route method on path is served by, as Dispatch's OpenAPI document of path's
// version holds it, and false where the document holds none.
func routeOf(t *testing.T, method, path string) (contractRoute, bool) {
	t.Helper()
	dir := contractV1
	if strings.HasPrefix(path, "/api/v2/") {
		dir = contractV2
	}
	entries, err := os.ReadDir(filepath.Join(dir, "paths"))
	if err != nil {
		t.Errorf("read the contract's paths: %v", err)
		return contractRoute{}, false
	}
	segments := strings.Split(path, "/")
	for _, entry := range entries {
		template, err := url.PathUnescape(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			t.Errorf("read the contract's path %s: %v", entry.Name(), err)
			continue
		}
		parts := strings.Split(template, "/")
		if len(parts) != len(segments) {
			continue
		}
		params := map[string]string{}
		for i, part := range parts {
			if name, ok := strings.CutPrefix(part, "{"); ok && strings.HasSuffix(name, "}") {
				params[strings.TrimSuffix(name, "}")] = segments[i]
			} else if part != segments[i] {
				params = nil
				break
			}
		}
		if params == nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "paths", entry.Name()))
		if err != nil {
			t.Errorf("read the contract's path %s: %v", template, err)
			return contractRoute{}, false
		}
		var operations map[string]json.RawMessage
		if err := json.Unmarshal(raw, &operations); err != nil {
			t.Errorf("decode the contract's path %s: %v", template, err)
			return contractRoute{}, false
		}
		operation, ok := operations[strings.ToLower(method)]
		if !ok {
			return contractRoute{}, false
		}
		route := contractRoute{dir: dir, params: params}
		if err := json.Unmarshal(operation, &route); err != nil {
			t.Errorf("decode the contract's %s %s: %v", method, template, err)
			return contractRoute{}, false
		}
		return route, true
	}
	return contractRoute{}, false
}

// answer is the component the route names for its answer of status 200, the first where it names
// a choice of several.
func (r contractRoute) answer() string {
	schema := r.Responses["200"].Content["application/json"].Schema
	if choices, ok := schema["oneOf"].([]any); ok && len(choices) > 0 {
		schema, _ = choices[0].(map[string]any)
	}
	ref, _ := schema["$ref"].(string)
	return strings.TrimPrefix(ref, "#/components/schemas/")
}

// contractProblems is each way value departs from schema, a schema of the OpenAPI document in dir,
// at names value in each: a member of an object the schema does not declare, a required member
// value leaves out, a word outside the schema's enum, or a value of a type the schema does not
// allow.
func contractProblems(t *testing.T, dir string, schema map[string]any, value any, at string) []string {
	t.Helper()
	if ref, ok := schema["$ref"].(string); ok {
		component := contractComponent(t, dir, strings.TrimPrefix(ref, "#/components/schemas/"))
		if component == nil {
			return []string{at + " is of a component the contract does not hold"}
		}
		return contractProblems(t, dir, component, value, at)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		choices, ok := schema[key].([]any)
		if !ok {
			continue
		}
		var problems []string
		for _, choice := range choices {
			branch, _ := choice.(map[string]any)
			found := contractProblems(t, dir, branch, value, at)
			if len(found) == 0 {
				return nil
			}
			problems = append(problems, found...)
		}
		return problems
	}
	var problems []string
	if words, ok := schema["enum"].([]any); ok && !slices.ContainsFunc(words, func(word any) bool { return reflect.DeepEqual(word, value) }) {
		problems = append(problems, fmt.Sprintf("%s is %v, which the contract's words %v do not hold", at, value, words))
	}
	if types := contractTypes(schema["type"]); len(types) > 0 && !slices.Contains(types, jsonType(value)) &&
		!(jsonType(value) == "integer" && slices.Contains(types, "number")) {
		problems = append(problems, fmt.Sprintf("%s is a %s, where the contract takes %v", at, jsonType(value), types))
	}
	if object, ok := value.(map[string]any); ok {
		properties, _ := schema["properties"].(map[string]any)
		for name, member := range object {
			property, declared := properties[name].(map[string]any)
			if !declared {
				problems = append(problems, fmt.Sprintf("%s holds %s, which the contract does not declare", at, name))
				continue
			}
			problems = append(problems, contractProblems(t, dir, property, member, at+"."+name)...)
		}
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if _, held := object[name.(string)]; !held {
				problems = append(problems, fmt.Sprintf("%s leaves out %s, which the contract requires", at, name))
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		list, _ := value.([]any)
		for i, item := range list {
			problems = append(problems, contractProblems(t, dir, items, item, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return problems
}

// contractTypes is the types a schema's type names, one or several.
func contractTypes(named any) []string {
	switch named := named.(type) {
	case string:
		return []string{named}
	case []any:
		var types []string
		for _, name := range named {
			if s, ok := name.(string); ok {
				types = append(types, s)
			}
		}
		return types
	}
	return nil
}

// jsonType is the JSON Schema type of value, decoded from JSON.
func jsonType(value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if value == math.Trunc(value) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	}
	return "object"
}

// contractDispatch is a stand-in Dispatch for the held reporter. It serves each request by the
// route Dispatch's OpenAPI documents hold for it (routeOf), and fails the test on a request they
// hold no route for and on a body the route's input does not take (contractProblems). It answers
// with the component the route names for its answer, with the members the reporter reads set: an
// attempt's held report this session's accepted attempt, a session's its own count, and a read of
// a message one attempt the session accepted and nothing settled, as Dispatch holds the attempt of
// each line a plugin accepted. It keeps the method, route and body of each request.
func contractDispatch(t *testing.T) (*http.Client, string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s %s: %v", r.Method, r.URL.Path, err)
		}
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(body))
		mu.Unlock()
		route, ok := routeOf(t, r.Method, r.URL.Path)
		if !ok {
			t.Errorf("Dispatch's OpenAPI documents hold no route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if len(body) > 0 {
			var value any
			if err := json.Unmarshal(body, &value); err != nil {
				t.Errorf("%s %s sends a body that is no JSON: %v", r.Method, r.URL.Path, err)
			}
			for _, problem := range contractProblems(t, route.dir, route.RequestBody.Content["application/json"].Schema, value, "the body") {
				t.Errorf("%s %s: %s", r.Method, r.URL.Path, problem)
			}
		}
		component := route.answer()
		var set map[string]any
		switch component {
		case "SessionHeldResponse":
			set = map[string]any{"session_id": route.params["session_id"]}
		case "AcceptedMessageDelivery":
			attempt, err := strconv.Atoi(route.params["attempt"])
			if err != nil {
				t.Errorf("the held report %s names no attempt: %v", r.URL.Path, err)
			}
			set = map[string]any{"message_id": route.params["id"], "attempt": attempt, "session_id": "bridge-session", "accepted_at": contractInstant}
		case "MessageReadV2":
			delivery := contractAnswer(t, route.dir, "MessageDelivery", map[string]any{
				"message_id": route.params["id"], "attempt": 1, "session_id": "bridge-session", "state": deliverySent, "accepted_at": contractInstant,
			})
			set = map[string]any{"id": route.params["id"], "author": map[string]any{"kind": "user", "id": "person"}, "deliveries": []json.RawMessage{delivery}}
		case "MessageReplyResult":
			set = map[string]any{"id": "reply-1", "author": map[string]any{"kind": "session", "id": "bridge-session"}}
		}
		encoded := contractAnswer(t, route.dir, component, set)
		if encoded == nil {
			http.Error(w, "the stand-in has no answer of the contract", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(server.Close)
	return server.Client(), server.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

// heldParityRun is what one run of the frame script left: the journal's records as runHeldParity
// compares them, and how often the bridge wrote each line to Claude Code.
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
// record that names none, or another than the run's others, still differs. Whether a take's
// first evidence is the frame's echo or its row is a race the bridge does not decide, and so is
// whether the evidence that follows a take on the row comes before a sync covers that row, and is
// journaled as a take of its own (provesRowTake): so each Send's take records are one take, its
// first, in its place, with an echo or a row as one evidence. A take of another Send, one on a
// result, which follows the echo on the same stream, or one in another place among the other
// records, still differs.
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
	pids, starts, captures, takes := map[int]int{}, map[string]int{}, map[string]int{}, map[JournalAttempt]bool{}
	for _, record := range r.journal() {
		if record.Kind == JournalTake {
			a := JournalAttempt{ID: record.ID, UUID: record.UUID}
			if takes[a] {
				continue
			}
			takes[a] = true
			if record.Evidence == JournalEvidenceEcho || record.Evidence == JournalEvidenceRow {
				record.Evidence, record.RowFound = "", false
			}
		}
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
// answers and receipts are required step by step in both runs, and the journal's records, each
// Send's takes as one (runHeldParity), and the writes of each line to Claude Code are compared. The
// reporting run did report: the Send's attempt held behind_undecided, then cleared.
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
			t.Errorf("the journal with held reports differs from the journal without at record %d:\nwith:    %s\nwithout: %s", i, got, want)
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

// enumOf is the words member of component, in the OpenAPI document in dir, takes, null left out.
func enumOf(t *testing.T, dir, component, member string) []string {
	t.Helper()
	properties, _ := contractComponent(t, dir, component)["properties"].(map[string]any)
	property, _ := properties[member].(map[string]any)
	words, _ := property["enum"].([]any)
	var held []string
	for _, word := range words {
		if s, ok := word.(string); ok {
			held = append(held, s)
		}
	}
	if len(held) == 0 {
		t.Fatalf("the contract's %s.%s holds no words", component, member)
	}
	slices.Sort(held)
	return held
}

// undeclared is each member of typ, by its JSON name, that component of the OpenAPI document in
// dir does not declare.
func undeclared(t *testing.T, dir, component string, typ reflect.Type) []string {
	t.Helper()
	properties, _ := contractComponent(t, dir, component)["properties"].(map[string]any)
	var missing []string
	for field := range typ.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous || name == "" || name == "-" {
			continue
		}
		if _, ok := properties[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing
}

// TestHeldReportsAreDispatchsContract holds what the bridge sends Dispatch and reads of its
// answers (heldreport.go, takenreport.go) to Dispatch's OpenAPI documents, as the contracts
// package holds them: each body the reporter posts, for each reason it reports, which the
// stand-in checks against the input of the route it finds for it (contractDispatch); each word it
// sends or decides by; the members it reads of a message's record; and the codes heldAgain reads.
func TestHeldReportsAreDispatchsContract(t *testing.T) {
	reasons := []HeldReason{HeldRecordUnsaved, HeldBehindUndecided, HeldUndecidedInput, HeldAwaitingTake, HeldOutputUnsaved, HeldOutputAndMessages}
	var attemptReasons, sessionReasons []string
	for _, reason := range reasons {
		if !reason.sessionOnly() {
			attemptReasons = append(attemptReasons, string(reason))
		}
		// No session's count counts a Send that waits for its own take alone.
		if reason != HeldAwaitingTake {
			sessionReasons = append(sessionReasons, string(reason))
		}
	}
	slices.Sort(attemptReasons)
	slices.Sort(sessionReasons)
	if held := enumOf(t, contractV2, "DeliveryHeldInput", "reason"); !slices.Equal(held, attemptReasons) {
		t.Errorf("an attempt's held report takes the reasons %v, the bridge reports %v", held, attemptReasons)
	}
	if held := enumOf(t, contractV2, "SessionHeldInput", "reason"); !slices.Equal(held, sessionReasons) {
		t.Errorf("a session's held report takes the reasons %v, the bridge reports %v", held, sessionReasons)
	}
	if held := enumOf(t, contractV1, "MessageReplyInput", "reason"); !slices.Contains(held, replyReasonTranscriptUnread) {
		t.Errorf("a reply takes the reasons %v, not the bridge's %q", held, replyReasonTranscriptUnread)
	}
	if held := enumOf(t, contractV2, "MessageDelivery", "write_receipt"); !slices.Contains(held, writeReceiptPending) {
		t.Errorf("an attempt's write receipt is one of %v, not the bridge's %q", held, writeReceiptPending)
	}

	if missing := undeclared(t, contractV2, "DeliveryTake", reflect.TypeFor[takenReport]()); len(missing) > 0 {
		t.Errorf("Dispatch's DeliveryTake declares no %v of the bridge's report of a take", missing)
	}
	if held, words := enumOf(t, contractV2, "DeliveryTake", "reason"), []string{takenRowUnsaved, takenTurnIncomplete}; !slices.Equal(held, words) {
		t.Errorf("a take's report takes the reasons %v, the bridge reports %v", held, words)
	}
	if held, words := enumOf(t, contractV2, "DeliveryTake", "tool_record"), []string{takenToolsNamed, takenToolsNone, takenToolsUnknown}; !slices.Equal(held, words) {
		t.Errorf("a take's report takes the tool records %v, the bridge reports %v", held, words)
	}

	for component, typ := range map[string]reflect.Type{
		"MessageReadV2":    reflect.TypeFor[heldThread](),
		"MessageWithTrees": reflect.TypeFor[heldThreadMessage](),
		"MessageDelivery":  reflect.TypeFor[heldDelivery](),
		"Actor":            reflect.TypeFor[heldActor](),
	} {
		if missing := undeclared(t, contractV2, component, typ); len(missing) > 0 {
			t.Errorf("Dispatch's %s declares no %v the bridge reads", component, missing)
		}
	}
	if missing := undeclared(t, contractV2, "MessageReadV2", reflect.TypeFor[heldThreadMessage]()); len(missing) > 0 {
		t.Errorf("Dispatch's MessageReadV2 declares no %v the bridge reads of a thread's root", missing)
	}

	states := []string{deliveryFailed, deliveryPending, deliveryQueued, deliverySent}
	if held := slices.Sorted(slices.Values(contractDeliveryAttemptStates)); !slices.Equal(held, states) {
		t.Errorf("an attempt is in the states %v, the bridge reads %v", held, states)
	}
	accepted := contractInstant
	for _, state := range contractDeliveryAttemptStates {
		open := heldDelivery{Attempt: 1, SessionID: "bridge-session", State: state, AcceptedAt: &accepted}
		if open.holds("bridge-session") == (state == deliveryFailed) {
			t.Errorf("holds reads an accepted attempt of state %s as open %t", state, open.holds("bridge-session"))
		}
	}

	for _, path := range []string{"/api/v2/messages/m", "/api/v2/messages/m/deliveries/1/held-reports"} {
		method := http.MethodPost
		if path == "/api/v2/messages/m" {
			method = http.MethodGet
		}
		route, ok := routeOf(t, method, path)
		if !ok {
			t.Fatalf("Dispatch's OpenAPI documents hold no route %s %s", method, path)
		}
		if status, _ := route.RefusalCodes[codeMessageNotFound].(float64); status != http.StatusNotFound {
			t.Errorf("%s %s refuses no message with %s at 404, which heldAgain takes as its last word", method, path, codeMessageNotFound)
		}
	}

	client, base, requests := contractDispatch(t)
	reporter := func() HeldReporter {
		return NewHeldReporter(HeldReporterConfig{DispatchURL: base, SessionID: "bridge-session", HTTP: client})
	}
	r := reporter()
	attempts := 0
	for _, reason := range append(slices.Clone(reasons), HeldNone) {
		if !reason.sessionOnly() {
			attempts++
			r.Attempt(HeldAttempt{MessageID: "m", Attempt: attempts}, reason)
		}
	}
	r.Message("held", HeldRecordUnsaved)
	for what, replied := range map[string]<-chan WithdrawalReplied{
		"the withdrawal":        r.WithdrawalReply("m", "the person pressed Stop"),
		"the give-up":           r.GivenUpReply("m", droppedByHook),
		"the cannot-tell reply": r.CannotTellReply("m"),
	} {
		if got := testwait.Receive(t, what+"'s post", replied); got.Err != nil || got.Attempt != 1 {
			t.Errorf("%s's post answered %+v, want attempt 1", what, got)
		}
	}
	testwait.Until(t, "each attempt's held report and the message's", func() (string, bool) {
		got := requests()
		reports := 0
		for _, request := range got {
			if strings.HasPrefix(request, "POST /api/v2/messages/") && strings.Contains(request, "/held-reports ") {
				reports++
			}
		}
		return strings.Join(got, "\n"), reports == attempts+1
	})
	r.Close(heldBoundPassed())
	for _, reason := range append(slices.Clone(reasons), HeldNone) {
		if reason == HeldAwaitingTake {
			continue
		}
		count := 2
		if reason == HeldNone {
			count = 0
		}
		s := reporter()
		s.Session(count, reason)
		s.Close(time.After(10 * time.Second))
	}
	routes := map[string]bool{}
	for _, request := range requests() {
		method, rest, _ := strings.Cut(request, " ")
		path, _, _ := strings.Cut(rest, " ")
		if route, ok := routeOf(t, method, path); ok {
			routes[method+" "+route.answer()] = true
		}
	}
	if want := []string{"GET MessageReadV2", "POST AcceptedMessageDelivery", "POST MessageReplyResult", "POST SessionHeldResponse"}; !slices.Equal(slices.Sorted(maps.Keys(routes)), want) {
		t.Errorf("the reporter called the routes answered by %v, want %v", slices.Sorted(maps.Keys(routes)), want)
	}
}
