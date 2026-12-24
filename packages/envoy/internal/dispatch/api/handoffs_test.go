package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func postHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/handoffs/"+phase, map[string]any{
		"actor": sessionActor(), "body": body,
	})
}

func recordedHandoff(t *testing.T, handler http.Handler, issueKey, phase, body string) model.HandoffSummary {
	t.Helper()
	response := postHandoff(t, handler, issueKey, phase, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s handoff: status=%d body=%s", phase, response.Code, response.Body.String())
	}
	return decodeBody[model.HandoffSummary](t, response)
}

func sameHandoff(a, b model.HandoffSummary) bool {
	return a.ID == b.ID && a.IssueKey == b.IssueKey && a.Phase == b.Phase && a.Version == b.Version &&
		a.Author.SameAs(b.Author) && a.CreatedAt.Equal(b.CreatedAt)
}

func handoffIDs(handoffs []model.HandoffSummary) []string {
	ids := make([]string, len(handoffs))
	for index, handoff := range handoffs {
		ids[index] = handoff.ID
	}
	return ids
}

func fortyKilobyteHandoff() string {
	var body strings.Builder
	body.WriteString("{\n  \"schemaVersion\": 1,\n  \"note\": \"a < b && c > d, \\u00e9 é \\/ \\\"quoted\\\"\",\n  \"proof\": [")
	for i := 0; body.Len() < 40<<10; i++ {
		if i > 0 {
			body.WriteString(",")
		}
		fmt.Fprintf(&body, "\n    {\"criterion\": \"criterion %d\",   \"evidence\": \"seen\"}", i)
	}
	body.WriteString("\n  ],\n  \"phase\": \"implement\", \"phase\": \"implement\"\n}\n")
	return body.String()
}

// A session's writes to one phase are versions 1 and 2, another phase counts from 1 on its own,
// and each write answers its metadata with no body, under the session that wrote it, and the
// write's recipients beside it (write_recipients).
func TestHandoffWritesNumberVersionsPerIssueAndPhase(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff versions", "spec")

	first := recordedHandoff(t, handler, issue.Key, "implement", `{"round":1}`)
	second := recordedHandoff(t, handler, issue.Key, "implement", `{"round":2}`)
	plan := recordedHandoff(t, handler, issue.Key, "plan", `{}`)
	if first.Version != 1 || second.Version != 2 || plan.Version != 1 {
		t.Fatalf("versions = %d, %d, %d (plan); want 1, 2, 1", first.Version, second.Version, plan.Version)
	}
	if first.IssueKey != issue.Key || first.Phase != "implement" || first.ID == second.ID {
		t.Fatalf("first = %#v, second = %#v", first, second)
	}
	if first.Author.Kind != "session" || first.Author.ID != sessionActor()["id"] {
		t.Fatalf("author = %#v, want the writing session", first.Author)
	}
	raw := postHandoff(t, handler, issue.Key, "implement", `{"round":3}`)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode write answer: %v", err)
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if want := []string{"author", "created_at", "id", "issue_key", "phase", "version", "write_recipients"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("write answer keys = %v, want %v", keys, want)
	}
}

// Writes racing on one issue and phase each take their own version: the issue's row lock orders
// them, so none collides on the unique version.
func TestConcurrentHandoffWritesTakeDistinctVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Concurrent handoffs", "spec")
	const writers = 5
	responses := make(chan *httptest.ResponseRecorder, writers)
	var wait sync.WaitGroup
	for i := range writers {
		wait.Go(func() {
			responses <- postHandoff(t, handler, issue.Key, "test", fmt.Sprintf(`{"writer":%d}`, i))
		})
	}
	wait.Wait()
	close(responses)
	var got []int
	for response := range responses {
		if response.Code != http.StatusCreated {
			t.Fatalf("concurrent write: status=%d body=%s", response.Code, response.Body.String())
		}
		got = append(got, decodeBody[model.HandoffSummary](t, response).Version)
	}
	sort.Ints(got)
	if want := []int{1, 2, 3, 4, 5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("versions = %v, want %v", got, want)
	}
}

// A 40 KB body reads back byte for byte, from the phase's latest and by id alike.
func TestHandoffBodyReadsBackExactlyAsWritten(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff round trip", "spec")
	body := fortyKilobyteHandoff()
	if len(body) < 40<<10 {
		t.Fatalf("fixture body is %d bytes, want at least 40 KB", len(body))
	}
	written := recordedHandoff(t, handler, issue.Key, "implement", body)

	for _, path := range []string{
		"/api/v1/issues/" + issue.Key + "/handoffs/implement/latest",
		"/api/v1/handoffs/" + written.ID,
	} {
		response := sessionRequest(t, handler, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		read := decodeBody[model.Handoff](t, response)
		if read.Body != body {
			t.Fatalf("GET %s body differs from the bytes written (%d read, %d written)", path, len(read.Body), len(body))
		}
		if !sameHandoff(read.HandoffSummary, written) {
			t.Fatalf("GET %s metadata = %#v, want %#v", path, read.HandoffSummary, written)
		}
	}
}

// The body cap is contracts.DispatchHandoffBodyMax bytes: a body of exactly that many is
// recorded, one byte more is 413 CAP_EXCEEDED naming the cap, and so is a request far past it.
func TestHandoffBodyCapIsEnforcedInBytes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff cap", "spec")
	wrapper := len(`{"a":""}`)
	atCap := `{"a":"` + strings.Repeat("x", contracts.DispatchHandoffBodyMax-wrapper) + `"}`
	if recordedHandoff(t, handler, issue.Key, "review", atCap).Version != 1 {
		t.Fatal("a body at the cap was not version 1")
	}
	for name, body := range map[string]string{
		"one byte over":        `{"a":"` + strings.Repeat("x", contracts.DispatchHandoffBodyMax-wrapper+1) + `"}`,
		"past the request cap": `{"a":"` + strings.Repeat("<", 2*contracts.DispatchHandoffBodyMax) + `"}`,
	} {
		response := postHandoff(t, handler, issue.Key, "review", body)
		if response.Code != http.StatusRequestEntityTooLarge || responseCode(t, response) != "CAP_EXCEEDED" ||
			!strings.Contains(response.Body.String(), fmt.Sprint(contracts.DispatchHandoffBodyMax)) {
			t.Fatalf("%s: status=%d body=%.300s, want 413 CAP_EXCEEDED naming the cap", name, response.Code, response.Body.String())
		}
	}
	if latest := decodeBody[model.Handoff](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/review/latest", nil)); latest.Version != 1 {
		t.Fatalf("a refused write was recorded: latest version %d", latest.Version)
	}
}

// What is not a handoff write is refused before anything is written: a body that is not one JSON
// object, a missing body, a phase that is not a slug, a bearer naming no session, and a person.
func TestHandoffWriteRefusals(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff refusals", "spec")
	path := "/api/v1/issues/" + issue.Key + "/handoffs/implement"
	for _, body := range []string{"[1]", `"text"`, "null", "{not json", "{} {}", ""} {
		response := postHandoff(t, handler, issue.Key, "implement", body)
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "HANDOFF_INPUT" {
			t.Fatalf("body %q: status=%d body=%s, want 400 HANDOFF_INPUT", body, response.Code, response.Body.String())
		}
	}
	for name, tc := range map[string]struct {
		response *httptest.ResponseRecorder
		status   int
		code     string
	}{
		"no body": {
			sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": sessionActor()}),
			http.StatusBadRequest, "HANDOFF_INPUT",
		},
		"a phase that is not a slug": {
			postHandoff(t, handler, issue.Key, "Implement", `{}`), http.StatusBadRequest, "HANDOFF_INPUT",
		},
		"a bearer naming no session": {
			sessionRequest(t, handler, http.MethodPost, path, map[string]any{"body": `{}`}),
			http.StatusBadRequest, "ACTOR_KIND",
		},
		"a bearer naming a user": {
			sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": map[string]any{"kind": "user", "id": "alice"}, "body": `{}`}),
			http.StatusBadRequest, "ACTOR_KIND",
		},
		"a person's cookie": {
			dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"body": `{}`}, "alice"),
			http.StatusForbidden, "HANDOFF_FORBIDDEN",
		},
		"an issue that does not exist": {
			postHandoff(t, handler, "TEST-999", "implement", `{}`), http.StatusNotFound, "NOT_FOUND",
		},
	} {
		if tc.response.Code != tc.status || responseCode(t, tc.response) != tc.code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", name, tc.response.Code, tc.response.Body.String(), tc.status, tc.code)
		}
	}
	list := decodeBody[[]model.HandoffSummary](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs", nil))
	if len(list) != 0 {
		t.Fatalf("refused writes recorded %v", list)
	}
}

// The list is every handoff's metadata, newest first and without bodies; latest answers a phase's
// newest, and a phase or id with none is 404 HANDOFF_NOT_FOUND.
func TestHandoffReadsListNewestFirstAndRefuseWhatIsAbsent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff reads", "spec")
	planned := recordedHandoff(t, handler, issue.Key, "plan", `{"step":"plan"}`)
	implemented := recordedHandoff(t, handler, issue.Key, "implement", `{"step":"implement"}`)
	again := recordedHandoff(t, handler, issue.Key, "implement", `{"step":"implement again"}`)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs", nil, "alice")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"body"`) {
		t.Fatalf("list: status=%d body=%s, want 200 with no bodies", response.Code, response.Body.String())
	}
	list := decodeBody[[]model.HandoffSummary](t, response)
	if !reflect.DeepEqual(handoffIDs(list), []string{again.ID, implemented.ID, planned.ID}) || !sameHandoff(list[0], again) {
		t.Fatalf("list = %#v, want newest first", list)
	}
	latest := decodeBody[model.Handoff](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/implement/latest", nil))
	if !sameHandoff(latest.HandoffSummary, again) || latest.Body != `{"step":"implement again"}` {
		t.Fatalf("latest = %#v, want version 2", latest)
	}

	for name, tc := range map[string]struct {
		path   string
		status int
		code   string
	}{
		"a phase with no handoff":  {"/api/v1/issues/" + issue.Key + "/handoffs/review/latest", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an issue with no handoff": {"/api/v1/issues/TEST-999/handoffs/plan/latest", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an id with no handoff":    {"/api/v1/handoffs/00000000-0000-0000-0000-000000000001", http.StatusNotFound, "HANDOFF_NOT_FOUND"},
		"an id that is not a uuid": {"/api/v1/handoffs/not-a-uuid", http.StatusBadRequest, "HANDOFF_ID_INPUT"},
		"a phase that is not slug": {"/api/v1/issues/" + issue.Key + "/handoffs/Plan/latest", http.StatusBadRequest, "HANDOFF_INPUT"},
	} {
		response := sessionRequest(t, handler, http.MethodGet, tc.path, nil)
		if response.Code != tc.status || responseCode(t, response) != tc.code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), tc.status, tc.code)
		}
	}
}

// A closed issue refuses a handoff write with 409 ISSUE_CLOSED, and its handoffs still read.
func TestClosedIssueRefusesHandoffWritesAndKeepsItsReads(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Closed handoffs", "spec")
	written := recordedHandoff(t, handler, issue.Key, "review", `{"verdict":"approve"}`)
	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}

	refused := postHandoff(t, handler, issue.Key, "review", `{"verdict":"again"}`)
	if refused.Code != http.StatusConflict || responseCode(t, refused) != "ISSUE_CLOSED" {
		t.Fatalf("write on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", refused.Code, refused.Body.String())
	}
	for _, path := range []string{
		"/api/v1/issues/" + issue.Key + "/handoffs",
		"/api/v1/issues/" + issue.Key + "/handoffs/review/latest",
		"/api/v1/handoffs/" + written.ID,
	} {
		if response := sessionRequest(t, handler, http.MethodGet, path, nil); response.Code != http.StatusOK {
			t.Fatalf("GET %s on a closed issue: status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	if list := decodeBody[[]model.HandoffSummary](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs", nil)); len(list) != 1 || !sameHandoff(list[0], written) {
		t.Fatalf("closed issue's handoffs = %#v, want only the one written before the close", list)
	}
}

// Each write appends one handoff.recorded on the issue, under the writing session: its payload is
// exactly {handoff_id, phase, version} for a body that names no wait, never the body, and it
// notifies no one.
func TestHandoffWriteAppendsHandoffRecordedWithoutTheBody(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff event", "spec")
	const secret = "the body never rides on the event"
	first := recordedHandoff(t, handler, issue.Key, "test", `{"note":"`+secret+`"}`)
	second := recordedHandoff(t, handler, issue.Key, "test", `{"note":"`+secret+` again"}`)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after=0&limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("an event carries the handoff body: %s", response.Body.String())
	}
	type recordedEvent struct {
		Type    string                     `json:"type"`
		Actor   model.Actor                `json:"actor"`
		Notify  bool                       `json:"notify"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	var recorded []recordedEvent
	for _, event := range decodeBody[[]recordedEvent](t, response) {
		if event.Type == "handoff.recorded" {
			recorded = append(recorded, event)
		}
	}
	if len(recorded) != 2 {
		t.Fatalf("handoff.recorded events = %d, want 2: %s", len(recorded), response.Body.String())
	}
	for index, handoff := range []model.HandoffSummary{first, second} {
		event := recorded[index]
		want := map[string]json.RawMessage{
			"handoff_id": json.RawMessage(fmt.Sprintf("%q", handoff.ID)),
			"phase":      json.RawMessage(`"test"`),
			"version":    json.RawMessage(fmt.Sprint(handoff.Version)),
		}
		if !reflect.DeepEqual(event.Payload, want) {
			t.Fatalf("event %d payload = %s, want exactly handoff_id, phase and version of %#v", index, event.Payload, handoff)
		}
		if event.Actor.Kind != "session" || event.Actor.ID != handoff.Author.ID || event.Notify {
			t.Fatalf("event %d actor = %#v notify = %v, want the writing session and no notification", index, event.Actor, event.Notify)
		}
	}
}

// A handoff whose body lists what it waits for (`waits_for`, a non-empty list of texts) carries
// that list on its handoff.recorded, in the body's order, and nothing else of the body; a body
// whose waits_for is empty, null, not a list, a list holding anything but texts, or a member of
// another name (`Waits_For`) carries none, as agent-infra's issue-stages-fill.py reads none there.
// A wait whose text holds an escaped U+0000 is taken, as the same escape in any other member is,
// and rides the event (jsonb, which holds no U+0000) with U+FFFD in its place.
func TestAHandoffThatWaitsCarriesItsWaitsOnItsEvent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Handoff waits", "spec")
	const secret = "the rest of the body never rides on the event"
	cases := []struct {
		body string
		want []string
	}{
		{`{"verdict":"PLANNED","note":"` + secret + `","waits_for":["b/requests/TEST-2.md","a/requests/TEST-1.md"]}`,
			[]string{"b/requests/TEST-2.md", "a/requests/TEST-1.md"}},
		{`{"waits_for":["VLX-3163"]}`, []string{"VLX-3163"}},
		{`{"waits_for":[]}`, nil},
		{`{"waits_for":null}`, nil},
		{`{"waits_for":"VLX-3163"}`, nil},
		{`{"waits_for":["VLX-3163",2]}`, nil},
		{`{"waits_for":["VLX-3163",null]}`, nil},
		{`{"Waits_For":["VLX-3163"]}`, nil},
		{`{"note":"a\u0000b","waits_for":["VLX-\u00003163"]}`, []string{"VLX-\uFFFD3163"}},
		{`{"note":"` + secret + `"}`, nil},
	}
	var written []model.HandoffSummary
	for _, c := range cases {
		written = append(written, recordedHandoff(t, handler, issue.Key, "architect", c.body))
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after=0&limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), secret) {
		t.Fatalf("an event carries the handoff body: %s", response.Body.String())
	}
	var recorded []map[string]any
	for _, event := range decodeBody[[]struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}](t, response) {
		if event.Type == "handoff.recorded" {
			recorded = append(recorded, event.Payload)
		}
	}
	if len(recorded) != len(cases) {
		t.Fatalf("handoff.recorded events = %d, want %d: %s", len(recorded), len(cases), response.Body.String())
	}
	for index, c := range cases {
		want := map[string]any{"handoff_id": written[index].ID, "phase": "architect", "version": float64(written[index].Version)}
		if c.want != nil {
			waits := make([]any, 0, len(c.want))
			for _, wait := range c.want {
				waits = append(waits, wait)
			}
			want["waits_for"] = waits
		}
		if !reflect.DeepEqual(recorded[index], want) {
			t.Errorf("the event of body %s carries %v, want %v", c.body, recorded[index], want)
		}
	}
}

func spilledHandoff(note string) string {
	return `{"note":"` + note + `","proof":"` + strings.Repeat("<", 200_000) + `"}`
}

// A handoff write is a keyed write: a retry under the same Idempotency-Key, which the `dispatch`
// command and the dashboard send with every attempt of one intent, is answered the first call's
// 201 as it stands, marked replayed, and records one version rather than a second. A changed
// handoff under that key is another request, 422 KEY_REUSED, read under the handoff write's own
// limit however large it is, and it records nothing.
func TestARetriedHandoffWriteReplaysItsAnswerAndRecordsOneVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Keyed handoff write", "spec")
	const key = "11111111-2222-3333-4444-555555555555"
	const body = `{"schemaVersion":1,"phase":"implement"}`
	write := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return pressedAs(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/implement",
			map[string]any{"actor": sessionActor(), "body": body}, "agent-token", nil, key)
	}

	first := write(body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first write: status=%d body=%s", first.Code, first.Body.String())
	}
	repeat := write(body)
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() {
		t.Fatalf("repeat = %d %s, want the first answer %d %s", repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
	}
	if replayed := repeat.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "?1" {
		t.Fatalf("repeat's %s = %q, want ?1: the key answered it, the handler did not run again", contracts.IdempotencyReplayedHeader, replayed)
	}
	reused := write(spilledHandoff("rewritten"))
	if reused.Code != http.StatusUnprocessableEntity || responseCode(t, reused) != contracts.IdempotencyKeyReused {
		t.Fatalf("a changed handoff under the key: status=%d body=%.300s, want 422 %s",
			reused.Code, reused.Body.String(), contracts.IdempotencyKeyReused)
	}

	listed := decodeBody[[]model.HandoffSummary](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs", nil))
	written := decodeBody[model.HandoffSummary](t, first)
	if len(listed) != 1 || !sameHandoff(listed[0], written) {
		t.Fatalf("the issue holds %#v, want exactly the one record %#v the first write made", listed, written)
	}
}

// A keyed handoff write past the megabyte the keyed layer holds in memory is spooled to a
// temporary file and read back whole for its handler, and its retry replays the first answer: the
// layer reads the handoff write's own limit (routeBody), not the megabyte every other JSON route
// reads.
func TestAKeyedHandoffWritePastAMegabyteSpillsAndReplays(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Spilled handoff write", "spec")
	const key = "22222222-3333-4444-5555-666666666666"
	body := spilledHandoff("spilled")
	wire, err := json.Marshal(map[string]any{"actor": sessionActor(), "body": body})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(wire)) <= keyedBodyInMemory || int64(len(wire)) > handoffRequestLimit {
		t.Fatalf("the write is %d bytes on the wire, want one past the %d the keyed layer holds in memory and inside the handoff write's %d",
			len(wire), keyedBodyInMemory, handoffRequestLimit)
	}
	write := func() *httptest.ResponseRecorder {
		t.Helper()
		return pressedAs(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/implement",
			map[string]any{"actor": sessionActor(), "body": body}, "agent-token", nil, key)
	}

	first := write()
	if first.Code != http.StatusCreated {
		t.Fatalf("first write: status=%d body=%.300s", first.Code, first.Body.String())
	}
	repeat := write()
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() ||
		repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("repeat = %d %s replayed=%q, want the first answer %d %s replayed",
			repeat.Code, repeat.Body.String(), repeat.Header().Get(contracts.IdempotencyReplayedHeader), first.Code, first.Body.String())
	}
	latest := decodeBody[model.Handoff](t, sessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs/implement/latest", nil))
	if latest.Version != 1 || latest.Body != body {
		t.Fatalf("the record is version %d of %d bytes, want version 1 of the %d written whole", latest.Version, len(latest.Body), len(body))
	}
}

// An answer a handoff write gets before its body is read waits for that body, read and
// discarded up to the write's own limit (routeBody): a body past handoffRequestLimit is answered
// 413 CAP_EXCEEDED in the early answer's place, one byte past the limit read, and a repeat whose
// key a first write still holds is answered 409 KEY_IN_FLIGHT once a body past a JSON body's
// megabyte has arrived whole.
func TestAnEarlyHandoffAnswerDrainsUpToTheHandoffWritesLimit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Drained handoff write", "spec")
	target := "/api/v1/issues/" + issue.Key + "/handoffs/implement"
	repeated := httptest.NewRequest(http.MethodPost, target, endlessBody(handoffRequestLimit-1))
	repeated.Header.Set("Content-Type", "application/json")
	repeated.SetPathValue("key", issue.Key)
	repeated.SetPathValue("phase", "implement")
	holdKeyInFlight(t, database, requestKeyAgentToken, "held", target, requestDigestOf(t, repeated, handoffWritePattern))

	for _, early := range []struct {
		name     string
		key      string
		size     int64
		status   int
		code     string
		wantRead int64
	}{
		{
			name: "a write refused for its key, past the handoff write's limit", key: "not a key",
			size: handoffRequestLimit + 1<<20, status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED",
			wantRead: handoffRequestLimit + 1,
		},
		{
			name: "a repeat while its first write runs, past a megabyte and inside the limit", key: "held",
			size: handoffRequestLimit - 1, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight,
			wantRead: handoffRequestLimit - 1,
		},
	} {
		t.Run(early.name, func(t *testing.T) {
			sent := endlessBody(early.size)
			request := httptest.NewRequest(http.MethodPost, target, sent)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set(contracts.IdempotencyKeyHeader, early.key)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := refusalOf(t, response); response.Code != early.status || code != early.code {
				t.Fatalf("status=%d body=%.300s, want %d %s", response.Code, response.Body.String(), early.status, early.code)
			}
			if read := sent.read.Load(); read != early.wantRead {
				t.Fatalf("read %d bytes of the %d-byte body, want %d", read, early.size, early.wantRead)
			}
		})
	}
}

// The Legion daemon of an issue's own project writes the handoff a step's completion carries as
// itself, its broker token proving legion-daemon:<the project>: the record's author is the daemon,
// proven, and step_session is the session that held the step, stored and read back on both routes.
// The access-log line names the daemon as the caller. Every other caller naming step_session is
// refused and records nothing: the daemon of another project (which may write this issue's other
// records as itself), a token that proves the daemon's session but holds no legion-status, one
// that holds legion-status but proves another session, and an ordinary session writing its own
// handoff. A blank step_session names no session and is refused the same way.
func TestTheIssuesDaemonWritesAStepsHandoffAsItselfNamingTheStepsSession(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newBrokerTokenRigOn(t, testServerOptions{logger: logger})
	caller := newBrokerCaller(t)
	for _, project := range []string{brokerTestProject, "OTH"} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create the project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	issue := createdIssue(t, "file the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "A handoff the daemon writes", "force": true,
	})).Key
	const daemonToken, otherDaemonToken, unscopedDaemonToken, roleToken, workerToken = "the-issues-daemon",
		"another-projects-daemon", "a-daemon-token-holding-no-legion-status", "a-role-token-holding-legion-status",
		"a-worker-token"
	rig.broker.Says(daemonToken, liveDaemonToken(caller.jkt))
	other := liveNamedToken(caller.jkt)
	other.Session, other.Projects, other.Scope = legionDaemonSessionPrefix+"OTH", []string{"OTH"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says(otherDaemonToken, other)
	unscoped := liveDaemonToken(caller.jkt)
	unscoped.Scope = "dispatch.write"
	rig.broker.Says(unscopedDaemonToken, unscoped)
	role := liveNamedToken(caller.jkt)
	role.Scope = ciphertoken.ScopeLegionStatus
	rig.broker.Says(roleToken, role)
	rig.broker.Says(workerToken, liveNamedToken(caller.jkt))
	write := func(token, version string, body map[string]any) *httptest.ResponseRecorder {
		if version == "v2" {
			sent := map[string]any{"phase": "test", "body": `{"head":"abc"}`}
			for key, value := range body {
				sent[key] = value
			}
			return rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/handoffs", token, sent))
		}
		sent := map[string]any{"body": `{"head":"abc"}`}
		for key, value := range body {
			sent[key] = value
		}
		return rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/test", token, sent))
	}

	for _, refused := range []struct {
		name, token, version, code string
		status                     int
		body                       map[string]any
		says                       string
	}{
		{"another project's daemon", otherDaemonToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, legionDaemonSessionPrefix + brokerTestProject},
		{"another project's daemon on v2", otherDaemonToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, legionDaemonSessionPrefix + brokerTestProject},
		{"the daemon's session without legion-status", unscopedDaemonToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "legion-status"},
		{"legion-status on another session", roleToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"an ordinary session naming a step", roleToken, "v2", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"a worker's token holding no legion-status", workerToken, "v1", "HANDOFF_FORBIDDEN", http.StatusForbidden, map[string]any{"step_session": "ses-tester"}, "the Legion daemon of the issue's own project"},
		{"the issue's daemon naming a blank step", daemonToken, "v1", "HANDOFF_INPUT", http.StatusBadRequest, map[string]any{"step_session": " "}, "step_session is blank"},
	} {
		answer := write(refused.token, refused.version, refused.body)
		body := decodeBody[refusalAnswer](t, answer)
		if answer.Code != refused.status || body.Code != refused.code || !strings.Contains(body.Error, refused.says) {
			t.Errorf("%s: status=%d body=%s, want %d %s saying %q", refused.name, answer.Code, answer.Body.String(), refused.status, refused.code, refused.says)
		}
	}
	shared := rig.serve(brokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/test", map[string]any{
		"actor": map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + brokerTestProject},
		"body":  `{"head":"abc"}`, "step_session": "ses-tester",
	}, "Bearer agent-token", ""))
	if body := decodeBody[refusalAnswer](t, shared); shared.Code != http.StatusForbidden || body.Code != "HANDOFF_FORBIDDEN" {
		t.Errorf("the shared token naming the daemon's session: status=%d body=%s, want 403 HANDOFF_FORBIDDEN", shared.Code, shared.Body.String())
	}
	if got := countRows(t, rig.database, "select count(*) from handoffs where issue_key = $1", issue); got != 0 {
		t.Fatalf("the refused writes stored %d handoffs, want none", got)
	}

	for i, version := range []string{"v1", "v2"} {
		before := len(accessLines(t, logged))
		written := write(daemonToken, version, map[string]any{"step_session": "ses-tester"})
		if written.Code != http.StatusCreated {
			t.Fatalf("the daemon's %s write: status=%d body=%s, want 201", version, written.Code, written.Body.String())
		}
		handoff := decodeBody[model.HandoffSummary](t, written)
		daemonSession := legionDaemonSessionPrefix + brokerTestProject
		if handoff.Version != i+1 || handoff.Author.Kind != "session" || handoff.Author.ID != daemonSession || !handoff.Author.Proven {
			t.Fatalf("the daemon's %s write = %+v, want version %d by the proven session %s", version, handoff, i+1, daemonSession)
		}
		if handoff.StepSession == nil || *handoff.StepSession != "ses-tester" {
			t.Fatalf("the daemon's %s write stored step_session %v, want ses-tester", version, handoff.StepSession)
		}
		read := decodeBody[model.Handoff](t, rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/handoffs/"+handoff.ID, daemonToken, nil)))
		if read.StepSession == nil || *read.StepSession != "ses-tester" || read.Author.ID != daemonSession {
			t.Fatalf("the %s handoff read back = %+v, want step_session ses-tester by %s", version, read.HandoffSummary, daemonSession)
		}
		lines := accessLines(t, logged)[before:]
		if len(lines) == 0 {
			t.Fatalf("the daemon's %s write wrote no access-log line", version)
		}
		for _, want := range []string{`caller_kind=session`, `caller=` + daemonSession + ` `, `credential=broker-token:` + brokerTestPerson} {
			if !strings.Contains(lines[0]+" ", want) {
				t.Errorf("the daemon's %s write's access-log line %q does not carry %q", version, lines[0], want)
			}
		}
	}

	own := write(roleToken, "v1", nil)
	if own.Code != http.StatusCreated {
		t.Fatalf("a session's own handoff: status=%d body=%s, want 201", own.Code, own.Body.String())
	}
	if handoff := decodeBody[model.HandoffSummary](t, own); handoff.StepSession != nil {
		t.Fatalf("a session's own handoff stored step_session %q, want none", *handoff.StepSession)
	}
}

func TestAProvenWorkerReportsTheCurrentLaunchWithoutTheDaemon(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	daemon := rig.credential(t, legionDaemonToken)
	const session = "ses-reporting-worker"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const ordinaryBody = "{\n  \"summary\": \"An ordinary handoff, not a completion\"\n}"
	const reportBody = "{\n  \"summary\": \"Ready for review\",\n  \"waits_for\": [\"readiness review\"]\n}"
	worker := newBrokerCaller(t)
	workerToken := liveNamedToken(worker.jkt)
	workerToken.Session = session
	rig.broker.Says("reporting-worker", workerToken)
	other := newBrokerCaller(t)
	otherToken := liveNamedToken(other.jkt)
	otherToken.Session = "ses-other-worker"
	rig.broker.Says("other-worker", otherToken)
	reportRequest := func(caller *brokerCaller, token, path string, body map[string]any, key string) *http.Request {
		t.Helper()
		request := caller.presenting(t, http.MethodPut, path, token, body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return request
	}
	writeReport := func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(reportRequest(worker, "reporting-worker", path, body, key))
	}
	readReport := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(worker.presenting(t, http.MethodGet, path, "reporting-worker", nil))
	}

	prefix := "/api/v2/issues/" + issue
	older, current := uuid.NewString(), uuid.NewString()
	stepPath := func(run string) string { return prefix + "/steps/" + run }
	runPath := func(run string) string { return prefix + "/runs/" + run }
	launchPath := func(run string, launch int) string { return fmt.Sprintf("%s/launches/%d", runPath(run), launch) }
	start := func(run string, body map[string]any) {
		t.Helper()
		wantStatus(t, "project the start of "+run, daemon.send(t, http.MethodPut, stepPath(run), body), http.StatusOK)
	}
	started := implementerStart(daemonSessionOf(brokerTestProject))
	start(older, started)

	legacy := wantStatus(t, "write an ordinary handoff on the old route",
		rig.serve(worker.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/implement", "reporting-worker",
			map[string]any{"body": ordinaryBody})), http.StatusCreated)
	ordinary := decodeBody[model.HandoffSummary](t, legacy)
	readHandoff := func(id string) model.Handoff {
		t.Helper()
		return decodeBody[model.Handoff](t, wantStatus(t, "read handoff "+id,
			rig.asPerson(t, http.MethodGet, "/api/v1/handoffs/"+id, nil), http.StatusOK))
	}
	if ordinary.ID == "" || ordinary.Version != 1 || readHandoff(ordinary.ID).Body != ordinaryBody {
		t.Fatalf("the old route did not store ordinary handoff text: %s", legacy.Body.String())
	}
	if fields := decodeBody[map[string]json.RawMessage](t, legacy); fields["run"] != nil || fields["launch"] != nil || fields["receipt"] != nil {
		t.Fatalf("the old route answered a report receipt: %s", legacy.Body.String())
	}
	reportEvents := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, issue)
	}
	if got := reportEvents(); got != 0 {
		t.Fatalf("the ordinary handoff accepted %d workflow reports, want 0", got)
	}

	olderBinding, firstBinding, latestBinding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	bind := func(run string, launch, start int, binding string) {
		t.Helper()
		path := launchPath(run, launch)
		bound := daemon.send(t, http.MethodPut, path, map[string]any{"session": session, "start": start, "binding_id": binding})
		if bound.Code != http.StatusOK {
			t.Errorf("bind %s with start %d: status=%d body=%s, want 200", path, start, bound.Code, bound.Body.String())
		}
	}
	bind(older, 1, 1, olderBinding)
	oldPath, path := runPath(older)+"/report", runPath(current)+"/report"
	report := map[string]any{"launch": 2, "binding_id": latestBinding, "summary": "Ready for review", "commit": commit, "body": reportBody}
	oldReport := withFields(report, map[string]any{"launch": 1, "binding_id": olderBinding})
	retired := wantStatus(t, "cancel a launch before it reports",
		daemon.send(t, http.MethodDelete, launchPath(older, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, retired); fields["receipt"] != nil {
		t.Fatalf("a launch that had not reported returned a receipt: %s", retired.Body.String())
	}
	wantStatus(t, "refuse a report after retirement but before its step projection ends",
		writeReport(oldPath, oldReport, ""), http.StatusConflict)
	wantStatus(t, "project retirement of the old run",
		daemon.send(t, http.MethodPut, stepPath(older), implementerEnd(daemonSessionOf(brokerTestProject), "stopped", stepEnd)), http.StatusOK)
	start(current, withFields(started, map[string]any{"started_at": stepEnd}))
	bind(current, 1, 2, firstBinding)
	bind(current, 2, 2, latestBinding)
	withoutBody := withFields(report, nil)
	delete(withoutBody, "body")

	for _, refused := range []struct {
		name, path string
		body       map[string]any
		status     int
	}{
		{"retired run", oldPath, oldReport, http.StatusConflict},
		{"superseded launch in the same session", path, withFields(report, map[string]any{"launch": 1, "binding_id": firstBinding}), http.StatusConflict},
		{"superseded binding on the newest launch number", path, withFields(report, map[string]any{"binding_id": firstBinding}), http.StatusConflict},
		{"unreported implementer commit", path, withFields(report, map[string]any{"commit": ""}), http.StatusBadRequest},
		{"missing implementer handoff body", path, withoutBody, http.StatusBadRequest},
		{"body that is not a JSON object", path, withFields(report, map[string]any{"body": "[]"}), http.StatusBadRequest},
	} {
		got := writeReport(refused.path, refused.body, "")
		if got.Code != refused.status {
			t.Errorf("%s: status=%d body=%s, want %d", refused.name, got.Code, got.Body.String(), refused.status)
		}
	}
	if got := rig.serve(reportRequest(other, "other-worker", path, report, "")); got.Code != http.StatusForbidden {
		t.Errorf("another proven worker's report: status=%d body=%s, want 403", got.Code, got.Body.String())
	}
	forged := withFields(report, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	if got := rig.serve(brokerRequest(t, http.MethodPut, path, forged, "Bearer agent-token", "")); got.Code < 400 || got.Code >= 500 {
		t.Errorf("an unproven caller naming the bound session in actor: status=%d body=%s, want a refusal", got.Code, got.Body.String())
	}
	wantStatus(t, "no receipt before the current worker reports", readReport(path), http.StatusNotFound)

	type receipt struct {
		ID             string `json:"id"`
		Issue          string `json:"issue"`
		Run            string `json:"run"`
		Launch         int    `json:"launch"`
		Session        string `json:"session"`
		Summary        string `json:"summary"`
		Commit         string `json:"commit"`
		Body           string `json:"body"`
		HandoffID      string `json:"handoff_id"`
		HandoffVersion int    `json:"handoff_version"`
		Status         string `json:"status"`
		Reason         string `json:"reason"`
	}
	key := uuid.NewString()
	first := wantStatus(t, "accept the current worker's report without the daemon", writeReport(path, report, key), http.StatusOK)
	accepted := decodeBody[receipt](t, first)
	if accepted.ID == "" || accepted.Issue != issue || accepted.Run != current || accepted.Launch != 2 ||
		accepted.Session != session || accepted.Summary != "Ready for review" || accepted.Commit != commit ||
		accepted.Body != reportBody || accepted.HandoffID == "" || accepted.HandoffVersion != 2 ||
		accepted.Status != "accepted" || accepted.Reason != "" {
		t.Fatalf("accepted receipt = %+v, want the current launch, exact report, and handoff version 2", accepted)
	}
	wantStatus(t, "refuse the same owner's other session replaying the first HTTP key",
		rig.serve(reportRequest(other, "other-worker", path, report, key)), http.StatusForbidden)
	lost, err := rig.database.Pool.Exec(t.Context(), `
		update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'
		where idempotency_key = $1 and committed_at is not null
	`, key)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("discard the committed HTTP answer: %v (%d rows)", err, lost.RowsAffected())
	}
	recovered := wantStatus(t, "recover the receipt from a lost HTTP answer", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, recovered); !replayed(recovered) || got != accepted {
		t.Fatalf("recovered receipt = %+v, replayed = %t, want %+v", got, replayed(recovered), accepted)
	}
	expireReportKey := func(key string) {
		t.Helper()
		tag, err := rig.database.Pool.Exec(t.Context(),
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("expire the report's request key: %v (%d rows)", err, tag.RowsAffected())
		}
	}
	expireReportKey(key)
	repeated := wantStatus(t, "retry the lost answer after the HTTP key expires", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, repeated); replayed(repeated) || got != accepted {
		t.Fatalf("retried receipt = %+v, replayed = %t, want the first receipt from durable storage: %+v", got, replayed(repeated), accepted)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"worker": readReport(path),
		"daemon": daemon.send(t, http.MethodGet, path, nil),
	} {
		if got := decodeBody[receipt](t, wantStatus(t, "read the receipt as the "+name, response, http.StatusOK)); got != accepted {
			t.Fatalf("receipt for the %s = %+v, want %+v", name, got, accepted)
		}
	}
	if fields := decodeBody[map[string]json.RawMessage](t, first); fields["binding_id"] != nil {
		t.Fatalf("the receipt echoed the worker's private binding: %s", first.Body.String())
	}
	wantStatus(t, "refuse another worker's read",
		rig.serve(other.presenting(t, http.MethodGet, path, "other-worker", nil)), http.StatusForbidden)
	wantStatus(t, "refuse a changed report while the first receipt stands",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), ""), http.StatusConflict)
	if got := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 1 {
		t.Fatalf("stored reports = %d, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from handoffs where issue_key = $1`, issue); got != 2 {
		t.Fatalf("stored handoffs = %d, want the ordinary handoff and one report handoff", got)
	}
	if got := readHandoff(accepted.HandoffID); got.Version != accepted.HandoffVersion || got.Body != reportBody || got.Author.ID != session {
		t.Fatalf("stored report handoff = %+v, want the receipt's version and exact body", got)
	}
	var handoffEvents int
	var handoffEventMatches bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(bool_and(
			payload = jsonb_build_object('handoff_id', $2::text, 'phase', 'implement',
				'version', $3::integer, 'waits_for', jsonb_build_array('readiness review'::text))
			and actor->>'kind' = 'session' and actor->>'id' = $4), false)
		from events where issue_key = $1 and type = 'handoff.recorded' and payload->>'handoff_id' = $2
	`, issue, accepted.HandoffID, accepted.HandoffVersion, session).Scan(&handoffEvents, &handoffEventMatches); err != nil {
		t.Fatalf("read the report handoff's events: %v", err)
	}
	if handoffEvents != 1 || !handoffEventMatches {
		t.Fatalf("the report handoff has %d events, matching the worker and handoff payload: %t; want one matching event", handoffEvents, handoffEventMatches)
	}
	if got := reportEvents(); got != 1 {
		t.Fatalf("report acceptance events = %d, want one", got)
	}
	var named bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select payload = jsonb_build_object('run', $2::text, 'receipt', $3::text)
		from events where issue_key = $1 and type = 'workflow.report.accepted'
	`, issue, current, accepted.ID).Scan(&named); err != nil || !named {
		t.Fatalf("the acceptance event does not carry exactly the run and receipt IDs: %v", err)
	}
	if projected := stepOf(t, rig.handler, issue, current); projected.EndedAt != nil || projected.Result != "" {
		t.Fatalf("accepting a report ended the daemon's run: %+v", projected)
	}

	returnPath := runPath(current) + "/report-returns/" + accepted.ID
	const reason = "The implementation branch has no open pull request"
	returnBody := map[string]any{"reason": reason}
	wantStatus(t, "refuse a worker returning its own report",
		rig.serve(worker.presenting(t, http.MethodPut, returnPath, "reporting-worker", returnBody)), http.StatusForbidden)
	wantStatus(t, "the issue daemon returns the report after checking its evidence",
		daemon.send(t, http.MethodPut, returnPath, returnBody), http.StatusOK)
	returned := accepted
	returned.Status, returned.Reason = "returned", reason
	replay := wantStatus(t, "retry the returned report under its original HTTP key", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, replay); !replayed(replay) || got != returned {
		t.Fatalf("receipt under the original key = %+v, replayed = %t, want %+v", got, replayed(replay), returned)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "read the returned receipt", readReport(path), http.StatusOK)); got != returned {
		t.Fatalf("current receipt after the return = %+v, want %+v", got, returned)
	}
	retryKey := uuid.NewString()
	direct := reportRequest(worker, "reporting-worker", path, report, retryKey)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(direct) }()
	forwarded := wantStatus(t, "the daemon forwards the same facts after the return",
		daemon.send(t, http.MethodPut, path, withFields(report, map[string]any{"session": session})), http.StatusOK)
	retried := wantStatus(t, "the worker resubmits the same facts under a new key", <-answered, http.StatusOK)
	next := decodeBody[receipt](t, retried)
	if replayed(retried) || next.ID == "" || next.ID == accepted.ID || next.Issue != issue || next.Run != current ||
		next.Launch != 2 || next.Session != session || next.Summary != accepted.Summary || next.Commit != commit ||
		next.Body != reportBody || next.HandoffID == "" || next.HandoffID == accepted.HandoffID ||
		next.HandoffVersion != 3 || next.Status != "accepted" || next.Reason != "" {
		t.Fatalf("resubmission receipt = %+v, replayed = %t, want a new accepted receipt with the same facts and handoff version 3", next, replayed(retried))
	}
	if got := decodeBody[receipt](t, forwarded); got != next {
		t.Fatalf("daemon and worker resubmitted the same facts but got different receipts: %+v and %+v", got, next)
	}
	replay = wantStatus(t, "replay the original HTTP key while its replacement stands", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, replay); !replayed(replay) || got != returned {
		t.Fatalf("original receipt after resubmission = %+v, replayed = %t, want %+v", got, replayed(replay), returned)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "read the new accepted receipt", daemon.send(t, http.MethodGet, path, nil), http.StatusOK)); got != next {
		t.Fatalf("current receipt after resubmission = %+v, want %+v", got, next)
	}
	var reports, currentAcceptances int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where state = 'accepted')
		from workflow_run_reports where issue_key = $1 and run_id = $2
	`, issue, current).Scan(&reports, &currentAcceptances); err != nil {
		t.Fatalf("count the run's reports: %v", err)
	}
	if reports != 2 || currentAcceptances != 1 {
		t.Fatalf("stored receipts = %d with %d accepted, want two with one accepted", reports, currentAcceptances)
	}
	if got := reportEvents(); got != 2 {
		t.Fatalf("crossed resubmissions left %d acceptance events, want two total", got)
	}
	if got := readHandoff(next.HandoffID); got.Author.ID != session {
		t.Fatalf("the new handoff was credited to %q, want the worker %q", got.Author.ID, session)
	}
	blocked := decodeBody[struct {
		Receipt receipt `json:"receipt"`
	}](t, wantStatus(t, "an accepted report wins over retiring its launch",
		daemon.send(t, http.MethodDelete, launchPath(current, 2), nil), http.StatusOK))
	if blocked.Receipt != next {
		t.Fatalf("retirement answered %+v, want the receipt that already stood: %+v", blocked.Receipt, next)
	}
	applied := next
	applied.Status = "applied"
	if got := decodeBody[receipt](t, wantStatus(t, "mark the accepted receipt applied",
		daemon.send(t, http.MethodPut, runPath(current)+"/report-applications/"+next.ID, nil), http.StatusOK)); got != applied {
		t.Fatalf("application answered %+v, want %+v", got, applied)
	}
	wantStatus(t, "project completion of the run",
		daemon.send(t, http.MethodPut, stepPath(current), implementerEnd(daemonSessionOf(brokerTestProject), "passed", stepEnd)), http.StatusOK)
	replacement := uuid.NewString()
	start(replacement, withFields(started, map[string]any{"started_at": stepEnd}))
	replacementBinding := uuid.NewString()
	bind(replacement, 1, 3, replacementBinding)
	if got := decodeBody[receipt](t, wantStatus(t, "read the earlier returned receipt after replacement",
		readReport(runPath(current)+"/reports/"+accepted.ID), http.StatusOK)); got != returned {
		t.Fatalf("earlier receipt after replacement = %+v, want %+v", got, returned)
	}
	expireReportKey(retryKey)
	repeated = wantStatus(t, "retry the applied receipt after its launch ended and its HTTP key expired",
		writeReport(path, report, retryKey), http.StatusOK)
	if got := decodeBody[receipt](t, repeated); replayed(repeated) || got != applied {
		t.Fatalf("applied receipt after replacement and key expiration = %+v, replayed = %t, want %+v", got, replayed(repeated), applied)
	}
	wantStatus(t, "refuse new facts from the replaced launch",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
	replacementPath := runPath(replacement) + "/report"
	replacementReport := withFields(report, map[string]any{"launch": 1, "binding_id": replacementBinding})
	cancelledReceipt := decodeBody[receipt](t, wantStatus(t, "accept the replacement run's report",
		writeReport(replacementPath, replacementReport, ""), http.StatusOK))
	cancelled := wantStatus(t, "cancel even after a receipt was accepted",
		daemon.send(t, http.MethodDelete, launchPath(replacement, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, cancelled); fields["receipt"] != nil {
		t.Fatalf("cancellation left a receipt to apply: %s", cancelled.Body.String())
	}
	wantStatus(t, "refuse applying the cancelled launch's receipt",
		daemon.send(t, http.MethodPut, runPath(replacement)+"/report-applications/"+cancelledReceipt.ID, nil), http.StatusConflict)
	if got := decodeBody[receipt](t, wantStatus(t, "read the accepted receipt after cancellation",
		readReport(replacementPath), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("cancellation changed the receipt from %+v to %+v", cancelledReceipt, got)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "retry the accepted report after cancellation",
		writeReport(replacementPath, replacementReport, ""), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("retry after cancellation = %+v, want %+v", got, cancelledReceipt)
	}
}
