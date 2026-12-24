package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeTokenGcloud is a gcloud that records the credential of each call and prints a new access
// token each time: token-1, token-2, and so on.
const fakeTokenGcloud = `#!/bin/sh
[ "$*" = "auth print-access-token" ] || exit 3
printf '%s\n' "$CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE" >> "$FAKE_DIR/credentials"
printf x >> "$FAKE_DIR/count"
echo "token-$(wc -c < "$FAKE_DIR/count" | tr -d ' ')"
`

// Whole entries, more than the partial response asks for, since the fake answers every field.
const (
	subscribeEntryA = `{"insertId":"i-1","jsonPayload":{"msg":"listener subscribe","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"],"dir":"/home/secret-dir","plugin":"omp"},
  "resource":{"labels":{"namespace_name":"ns-a","container_name":"listener-a","pod_name":"listener-a-7d9-x1","project_id":"example-project"},"type":"k8s_container"},
  "labels":{"k8s-pod/app":"listener"},"timestamp":"2026-12-01T00:10:00.5Z","severity":"INFO"}`
	subscribeEntryB = `{"insertId":"i-2","jsonPayload":{"msg":"listener subscribe","session_id":"ses_b","topics":[]},
  "resource":{"labels":{"namespace_name":"ns-b","container_name":"listener-b","pod_name":"listener-b-5c4-y2"}},"timestamp":"2026-12-01T00:20:00Z"}`
	unsubscribeEntry = `{"jsonPayload":{"msg":"listener unsubscribe","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]},
  "resource":{"labels":{"namespace_name":"ns-a","container_name":"listener-a","pod_name":"listener-a-7d9-x1"}},"timestamp":"2026-12-01T00:30:00Z"}`
	lifetimeEntry = `{"jsonPayload":{"msg":"session record lifetime resolved; a session record is dropped this long after its last write","lifetime":"secret-lifetime","ttl":"2h0m0s","live_window":"5m0s","gone_horizon":"1h0m0s","reap_interval":"1m0s"},
  "resource":{"labels":{"namespace_name":"ns-b","container_name":"listener-b","pod_name":"listener-b-5c4-y2"}},"timestamp":"2026-12-01T00:00:05Z"}`
	roleClaimEntry = `{"jsonPayload":{"msg":"listener role taken from a live predecessor because one side carries no client instance id","role":"secret-role","session_id":"ses_c","previous_session_id":"ses_secret"},
  "resource":{"labels":{"namespace_name":"ns-a","container_name":"listener-a","pod_name":"listener-a-7d9-x1"}},"timestamp":"2026-12-01T00:40:00Z"}`
)

// loggingCall is one entries.list call the fake Logging took: when the client sent it, its
// token, partial-response fields and body.
type loggingCall struct {
	sent   time.Time
	token  string
	fields string
	body   entriesRequest
}

// loggingRig is a fake Cloud Logging, which answers each entries.list call with answer, and a
// gcloud that prints a new access token each call.
type loggingRig struct {
	dir    string
	mu     sync.Mutex
	calls  []loggingCall
	server *httptest.Server
	cfg    logCopy
}

func newLoggingRig(t *testing.T, answer func(call loggingCall) (int, string)) *loggingRig {
	t.Helper()
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte(fakeTokenGcloud), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)
	rig := &loggingRig{dir: dir}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, err := time.Parse(time.RFC3339Nano, r.Header.Get("X-Test-Sent"))
		if err != nil {
			http.Error(w, "no sent time", http.StatusBadRequest)
			return
		}
		call := loggingCall{sent: sent, token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), fields: r.URL.Query().Get("fields")}
		if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "wrong method, path or content type", http.StatusBadRequest)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&call.body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rig.mu.Lock()
		rig.calls = append(rig.calls, call)
		code, body := answer(call)
		rig.mu.Unlock()
		if code == http.StatusTooManyRequests {
			http.Error(w, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, code)
			return
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(rig.server.Close)
	client := rig.server.Client()
	inner := client.Transport
	client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("X-Test-Sent", time.Now().UTC().Format(time.RFC3339Nano))
		return inner.RoundTrip(r)
	})
	rig.cfg = logCopy{
		gcloud: gcloud, project: "example-project", credentialFile: "/example/credential.json", root: rig.server.URL, client: client,
		out: filepath.Join(dir, "logs"), containers: []container{{"ns-a", "listener-a"}, {"ns-b", "listener-b"}}, reads: logReads,
		from: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC),
		dayFrom: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), dayTo: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC),
		split: time.Hour, attempts: 3, retryPause: time.Millisecond, pagePace: 20 * time.Millisecond, tokenEvery: time.Hour,
	}
	return rig
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (r *loggingRig) taken() []loggingCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *loggingRig) gcloudCalls(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "count"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(data)
}

func readFileRows(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func page(next string, entries ...string) string {
	return fmt.Sprintf(`{"entries":[%s],"nextPageToken":%q}`, strings.Join(entries, ","), next)
}

// The logs command reads each kind of line one span at a time through entries.list, over the
// listener's containers named by namespace and container, asks for each entry's time, resource
// labels and payload alone (the API refuses a path to one key inside them), follows each page,
// calls a page Logging refused with 429 again, keeps at least the page pace between calls, keeps
// of each entry its time, namespace, pod and container, the session of a session line, the topics
// of a subscribe or unsubscribe line and the settings of a start line, and on a second run reads
// no span whose file is written.
func TestTheLogReadKeepsTheAgreedFieldsOfEachSpan(t *testing.T) {
	refused := false
	rig := newLoggingRig(t, func(call loggingCall) (int, string) {
		firstHour := strings.Contains(call.body.Filter, `timestamp>="2026-12-01T00:00:00Z"`)
		switch {
		case !firstHour:
			return http.StatusOK, "{}"
		case strings.Contains(call.body.Filter, `jsonPayload.msg="listener subscribe"`) && call.body.PageToken == "" && !refused:
			refused = true
			return http.StatusTooManyRequests, ""
		case strings.Contains(call.body.Filter, `jsonPayload.msg="listener subscribe"`) && call.body.PageToken == "":
			return http.StatusOK, page("page-2", subscribeEntryA)
		case strings.Contains(call.body.Filter, `jsonPayload.msg="listener subscribe"`) && call.body.PageToken == "page-2":
			return http.StatusOK, page("", subscribeEntryB)
		case strings.Contains(call.body.Filter, `jsonPayload.msg="listener unsubscribe"`):
			return http.StatusOK, page("", unsubscribeEntry)
		case strings.Contains(call.body.Filter, `jsonPayload.msg="session record lifetime resolved; a session record is dropped this long after its last write"`):
			return http.StatusOK, page("", lifetimeEntry)
		case strings.Contains(call.body.Filter, `jsonPayload.msg="listener role taken from a live predecessor because one side carries no client instance id"`):
			return http.StatusOK, page("", roleClaimEntry)
		}
		return http.StatusOK, "{}"
	})
	cfg := rig.cfg
	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}

	for name, want := range map[string]string{
		"subscribe-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:10:00.5Z","namespace":"ns-a","pod":"listener-a-7d9-x1","container":"listener-a","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]}
{"timestamp":"2026-12-01T00:20:00Z","namespace":"ns-b","pod":"listener-b-5c4-y2","container":"listener-b","session_id":"ses_b","topics":[]}
`,
		"unsubscribe-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:30:00Z","namespace":"ns-a","pod":"listener-a-7d9-x1","container":"listener-a","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]}
`,
		"lifetime-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:00:05Z","namespace":"ns-b","pod":"listener-b-5c4-y2","container":"listener-b","live_window":"5m0s","gone_horizon":"1h0m0s","reap_interval":"1m0s"}
`,
		"role-claims-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:40:00Z","namespace":"ns-a","pod":"listener-a-7d9-x1","container":"listener-a","session_id":"ses_c"}
`,
		"reaped-2026-12-01T01-00-00Z.jsonl": "",
	} {
		if got := readFileRows(t, filepath.Join(cfg.out, name)); got != want {
			t.Errorf("%s holds\n%s\nwant\n%s", name, got, want)
		}
	}
	files, err := filepath.Glob(filepath.Join(cfg.out, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(logReads)*2 {
		t.Errorf("the read wrote %d files, want one for each read and span: %v", len(files), files)
	}
	for _, file := range files {
		for _, word := range []string{"secret", "insertId", "example-project", "k8s-pod", "severity", "plugin", "msg"} {
			if strings.Contains(readFileRows(t, file), word) {
				t.Errorf("%s holds %q, which the read does not keep", file, word)
			}
		}
	}

	calls := rig.taken()
	if len(calls) != len(logReads)*2+2 {
		t.Fatalf("entries.list was called %d times, want each read's two spans, the subscribe span's second page and its refused first page again", len(calls))
	}
	for i, call := range calls {
		if call.token != "token-1" || call.fields != "nextPageToken,entries(timestamp,resource/labels,jsonPayload)" ||
			!slices.Equal(call.body.ResourceNames, []string{"projects/example-project"}) ||
			call.body.OrderBy != "timestamp asc" || call.body.PageSize != 1000 {
			t.Errorf("call %d took token %q, fields %q and body %+v", i, call.token, call.fields, call.body)
		}
		if i > 0 && call.sent.Sub(calls[i-1].sent) < cfg.pagePace*9/10 {
			t.Errorf("call %d was sent %s after the one before, under the page pace %s", i, call.sent.Sub(calls[i-1].sent), cfg.pagePace)
		}
	}
	for _, part := range []string{
		`resource.type="k8s_container"`, `logName="projects/example-project/logs/stderr"`,
		`((resource.labels.namespace_name="ns-a" AND resource.labels.container_name="listener-a") OR (resource.labels.namespace_name="ns-b" AND resource.labels.container_name="listener-b"))`,
		`jsonPayload.msg="listener subscribe"`, `timestamp>="2026-12-01T00:00:00Z" AND timestamp<"2026-12-01T01:00:00Z"`,
	} {
		if !strings.Contains(calls[0].body.Filter, part) {
			t.Errorf("the first filter %q lacks %q", calls[0].body.Filter, part)
		}
	}
	if calls[1].body.Filter != calls[0].body.Filter || calls[1].body.PageToken != "" || calls[2].body.PageToken != "page-2" || calls[2].body.Filter != calls[0].body.Filter {
		t.Errorf("the refused page was not called again, then followed by its next page: %+v", calls[:3])
	}
	if n := rig.gcloudCalls(t); n != 1 {
		t.Errorf("gcloud printed %d tokens, want one for a read shorter than the token's age", n)
	}
	for line := range strings.Lines(readFileRows(t, filepath.Join(rig.dir, "credentials"))) {
		if strings.TrimSpace(line) != "/example/credential.json" {
			t.Errorf("gcloud ran with the credential %q, want the -credential-file", line)
		}
	}

	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	if again := rig.taken(); len(again) != len(calls) {
		t.Errorf("the second read called entries.list again for spans already written: %+v", again[len(calls):])
	}
}

// The read asks gcloud for a new token once the one it holds is -token-every old, and at once
// when Logging answers 401.
func TestTheLogReadPrintsANewTokenWhenItsAgeOrA401AsksForIt(t *testing.T) {
	tokens := func(calls []loggingCall) []string {
		var out []string
		for _, call := range calls {
			out = append(out, call.token)
		}
		return out
	}
	aged := newLoggingRig(t, func(loggingCall) (int, string) { return http.StatusOK, "{}" })
	cfg := aged.cfg
	cfg.reads, cfg.tokenEvery = []logRead{logReads[0]}, time.Nanosecond
	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}
	if got := tokens(aged.taken()); !slices.Equal(got, []string{"token-1", "token-2"}) {
		t.Errorf("a read whose token ages at once took the tokens %q, want a new one each call", got)
	}

	unauthorized := newLoggingRig(t, func(call loggingCall) (int, string) {
		if call.token == "token-1" {
			return http.StatusUnauthorized, `{"error":{"code":401}}`
		}
		return http.StatusOK, "{}"
	})
	cfg = unauthorized.cfg
	cfg.reads = []logRead{logReads[0]}
	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}
	if got := tokens(unauthorized.taken()); !slices.Equal(got, []string{"token-1", "token-2", "token-2"}) {
		t.Errorf("a read refused 401 took the tokens %q, want a new one after the 401 and kept after", got)
	}
}

// A refused call waits the seconds its Retry-After names, or the doubling pause where it names
// none it can read.
func TestARefusedCallWaitsItsRetryAfter(t *testing.T) {
	for value, want := range map[string]time.Duration{"7": 7 * time.Second, "0": 0, "": time.Minute, "soon": time.Minute, "-1": time.Minute} {
		header := http.Header{}
		if value != "" {
			header.Set("Retry-After", value)
		}
		if got := retryAfter(header, time.Minute); got != want {
			t.Errorf("Retry-After %q waits %s, want %s", value, got, want)
		}
	}
}

// A filter's `=` on jsonPayload.msg matches the whole message, so each read names its lines'
// messages whole, as the listener writes them, and the role-send read only a send forwarded to
// the holder.
func TestEachLogReadFiltersOnItsWholeMessage(t *testing.T) {
	want := map[string][]string{
		"subscribe":         {"listener subscribe"},
		"unsubscribe":       {"listener unsubscribe"},
		"reaped":            {"session reaper deleted the record of a session that reached the gone horizon with no clean stop"},
		"refused-principal": {"listener known-session record not written; the record may name another principal"},
		"refused-store":     {"listener known-session record not written; the registration is refused with the store's answer"},
		"lifetime":          {"session record lifetime resolved; a session record is dropped this long after its last write"},
		"kept":              {"session reaper kept a record it could not delete"},
		"relay-gone":        {"session relay stopped; the session has no record, so nothing relays it; the messages it held stand on the session's consumer, which delivers them when the session registers again, and nobody is delivered them where a stop or a reap deleted that consumer with the record"},
		"role-send":         {"listener publish role send"},
		"role-claims": {
			"listener role claim refused: the grant guard cannot vouch that the process holding the role under this session id stopped renewing it",
			"listener role taken from a live predecessor because one side carries no client instance id",
			"listener role claim refused: the role is held under this session id by another process",
			"listener role claim landed, but the handover of the session it replaces was not judged or its record did not store; the claim is answered 503 so its client claims again",
			"listener role claim refused: the takeover record of the claim did not store, so the role stays with its holder",
			"listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged",
		},
	}
	if len(logReads) != len(want) {
		t.Fatalf("the logs command makes %d reads, want %d", len(logReads), len(want))
	}
	cfg := logCopy{project: "example-project", containers: []container{{"ns", "listener"}}}
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, read := range logReads {
		filter := cfg.filter(read, day, day.Add(time.Hour))
		quoted := make([]string, len(want[read.name]))
		for i, msg := range want[read.name] {
			quoted[i] = `jsonPayload.msg="` + msg + `"`
		}
		if !strings.Contains(filter, " AND ("+strings.Join(quoted, " OR ")+") AND ") {
			t.Errorf("the %s read's filter %q names not exactly the whole messages %q", read.name, filter, want[read.name])
		}
	}
	if filter := cfg.filter(logReads[slices.IndexFunc(logReads, func(r logRead) bool { return r.name == "role-send" })], day, day.Add(time.Hour)); !strings.Contains(filter, `) AND jsonPayload.delivery_status="delivered" AND timestamp>=`) {
		t.Errorf("the role-send read's filter %q keeps sends that were not forwarded to the holder", filter)
	}
}

func TestTheLogsCommandRequiresItsInputs(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(testwait.Context(t), []string{"logs", "-project", "example-project", "-out", t.TempDir()}, io.Discard, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "-containers are required") {
		t.Errorf("a read naming no container exited %d with %q, want 2 naming -containers", code, stderr.String())
	}
	stderr.Reset()
	if code := run(testwait.Context(t), []string{"logs", "-project", "p", "-out", t.TempDir(), "-containers", "no-slash"}, io.Discard, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "is not <namespace>/<container>") {
		t.Errorf("a container with no namespace exited %d with %q, want 2", code, stderr.String())
	}
}
