package alertline

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/api/option"
)

func TestAnAlertIsOneWarnEntryWithItsFields(t *testing.T) {
	t.Parallel()
	text := "the model answered 529 six turns in a row: " + strings.Repeat("x", 4000)
	var written bytes.Buffer
	Log(context.Background(), slog.New(slog.NewJSONHandler(&written, nil)),
		Alert{Project: "LEGION", Kind: "provider-errors", Issue: "LEGION-208", Role: "planner", Key: "outbox/7", Text: text})
	var entry map[string]any
	if err := json.Unmarshal(written.Bytes(), &entry); err != nil {
		t.Fatalf("the alert wrote %q, want one JSON entry: %v", written.String(), err)
	}
	want := map[string]any{"level": "WARN", "msg": Message, "project": "LEGION", "kind": "provider-errors",
		"issue": "LEGION-208", "role": "planner", "key": "outbox/7", "text": text}
	for key, value := range want {
		if entry[key] != value {
			t.Errorf("the entry's %s is %v, want %v", key, entry[key], value)
		}
	}
	written.Reset()
	Log(context.Background(), slog.New(slog.NewJSONHandler(&written, nil)),
		Alert{Project: "LEGION", Kind: "session-store-fault", Issue: "LEGION", Key: "outbox/8", Text: "the session store could not be asked"})
	if strings.Contains(written.String(), `"role"`) {
		t.Errorf("an alert of no role wrote %s, want no role field", written.String())
	}
	written.Reset()
	quiet := slog.New(slog.NewJSONHandler(&written, &slog.HandlerOptions{Level: slog.LevelError}))
	Log(context.Background(), quiet, Alert{Project: "LEGION", Kind: "provider-errors", Issue: "LEGION-208", Text: text})
	if written.Len() != 0 {
		t.Errorf("a logger that drops WARN wrote %q, want nothing", written.String())
	}
}

type fakeTopics struct {
	mu       sync.Mutex
	status   int
	paths    []string
	messages [][]byte
}

func (f *fakeTopics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	var request struct {
		Messages []struct {
			Data string `json:"data"`
		} `json:"messages"`
	}
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, message := range request.Messages {
		data, err := base64.StdEncoding.DecodeString(message.Data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.messages = append(f.messages, data)
	}
	if f.status != 0 && f.status != http.StatusOK {
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"User not authorized to perform this action.","status":"PERMISSION_DENIED"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"messageIds":["1"]}`))
}

func (f *fakeTopics) published() ([]string, [][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...), append([][]byte(nil), f.messages...)
}

func routeTo(t *testing.T, logged *bytes.Buffer, server *httptest.Server, topic string) *Route {
	t.Helper()
	route, err := NewRoute(context.Background(), slog.New(slog.NewJSONHandler(logged, nil)), "LEGION", topic,
		option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

func TestARouteWithATopicPublishesTheAlertAsTheSinksProgramNotification(t *testing.T) {
	t.Parallel()
	topics := &fakeTopics{}
	server := httptest.NewServer(topics)
	defer server.Close()
	var logged bytes.Buffer
	route := routeTo(t, &logged, server, "projects/scratch-project/topics/legion-alerts")
	if err := route.Deliver(context.Background(), Alert{Project: "LEGION", Kind: "session-store-fault", Issue: "LEGION",
		Key: "outbox/8", Text: "the session store could not be asked"}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if err := route.Deliver(context.Background(), Alert{Project: "LEGION", Kind: "provider-errors", Issue: "LEGION-208",
		Role: "planner", Key: "outbox/7", Text: "the model answered 529 six turns in a row"}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	paths, messages := topics.published()
	if want := "POST /v1/projects/scratch-project/topics/legion-alerts:publish"; len(paths) != 2 || paths[0] != want || paths[1] != want {
		t.Fatalf("the route sent %v, want two publishes, each %s", paths, want)
	}
	if len(messages) != 2 {
		t.Fatalf("the topic took %d messages, want one per alert", len(messages))
	}
	for i, want := range []map[string]string{
		{"origin": "legion", "level": "notification", "subject": "Legion daemon of LEGION: session-store-fault on LEGION",
			"program": "Legion daemon of LEGION", "key": "legion/LEGION/outbox/8",
			"state": "firing", "summary": "session-store-fault on LEGION", "instructions": "the session store could not be asked"},
		{"origin": "legion", "level": "notification", "subject": "Legion daemon of LEGION: provider-errors on LEGION-208, role planner",
			"program": "Legion daemon of LEGION", "key": "legion/LEGION/outbox/7",
			"state": "firing", "summary": "provider-errors on LEGION-208, role planner", "instructions": "the model answered 529 six turns in a row"},
	} {
		var got map[string]string
		if err := json.Unmarshal(messages[i], &got); err != nil {
			t.Fatalf("message %d is %q, want one JSON object of strings: %v", i, messages[i], err)
		}
		if _, hasRun := want["url"]; !hasRun {
			link, err := url.Parse(got["url"])
			if err != nil || link.Scheme != "https" || link.Host != "cybermonklabs.github.io" || link.User != nil ||
				link.RequestURI() != "/legion/legion/running-legion/" || link.EscapedFragment() != "alerts" || link.String() != got["url"] {
				t.Errorf("alert without a run link points to %q, want the Alerts section of the Legion operator guide", got["url"])
			}
			delete(got, "url")
		}
		if len(got) != len(want) {
			t.Errorf("message %d is %v, want exactly %v", i, got, want)
		}
		for key, value := range want {
			if got[key] != value {
				t.Errorf("message %d's %s is %q, want %q", i, key, got[key], value)
			}
		}
	}
	if lines := strings.Count(logged.String(), `"msg":"legion alert"`); lines != 2 {
		t.Errorf("the route wrote %d alert lines, want one for each alert: %s", lines, logged.String())
	}
}

func TestAPublishTheTopicRefusesIsTheRoutesError(t *testing.T) {
	t.Parallel()
	topics := &fakeTopics{status: http.StatusForbidden}
	server := httptest.NewServer(topics)
	defer server.Close()
	var logged bytes.Buffer
	route := routeTo(t, &logged, server, "projects/scratch-project/topics/legion-alerts")
	alert := Alert{Project: "LEGION", Kind: "session-store-fault", Issue: "LEGION-9", Key: "outbox/9", Text: "the session store could not be asked"}
	err := route.Deliver(context.Background(), alert)
	if err == nil || !strings.Contains(err.Error(), "projects/scratch-project/topics/legion-alerts") {
		t.Fatalf("Deliver on a refusing topic = %v, want an error naming the topic", err)
	}
	if !strings.Contains(logged.String(), `"msg":"`+Message+`"`) {
		t.Errorf("the refused alert wrote no alert line: %s", logged.String())
	}
	topics.mu.Lock()
	topics.status = http.StatusOK
	topics.mu.Unlock()
	if err := route.Deliver(context.Background(), alert); err != nil {
		t.Fatalf("Deliver once the topic takes it = %v, want nil", err)
	}
}

func TestSNSPublishDistinguishesARefusalToObtainCredentials(t *testing.T) {
	const topic = "arn:aws:sns:us-west-2:111122223333:legion-alerts"
	const detail = "synthetic web identity detail"
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("synthetic-web-identity-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	credentials := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if err := r.ParseForm(); err != nil || r.Form.Get("Action") != "AssumeRoleWithWebIdentity" {
			t.Errorf("credential request action = %q, form error = %v", r.Form.Get("Action"), err)
		}
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>`+detail+`</Message></Error></ErrorResponse>`)
	}))
	t.Cleanup(credentials.Close)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("SNS received a publish request after STS refused credentials")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(sink.Close)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "missing-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "missing-credentials"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ENDPOINT_URL_STS", credentials.URL)
	t.Setenv("AWS_ENDPOINT_URL_SNS", sink.URL)
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::111122223333:role/legion-alerts")
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", token)

	route, err := NewSNSRoute(t.Context(), slog.New(slog.NewJSONHandler(io.Discard, nil)), "LEGION", topic)
	if err != nil {
		t.Fatal(err)
	}
	err = route.Deliver(t.Context(), Alert{Project: "LEGION", Issue: "LEGION-9", Key: "outbox/9"})
	if got := requests.Load(); got != 1 {
		t.Fatalf("STS received %d calls, want one credential request", got)
	}
	if err == nil || !strings.Contains(err.Error(), "STS: AssumeRoleWithWebIdentity") ||
		!strings.Contains(err.Error(), "StatusCode: 403") || !strings.Contains(err.Error(), "AccessDenied: "+detail) {
		t.Fatalf("Deliver = %v, want the STS credential refusal, status and service detail", err)
	}
}

func TestARouteWithNoTopicWritesTheAlertLineAndAnswersThatNoOneReceivedIt(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	route, err := NewRoute(context.Background(), slog.New(slog.NewJSONHandler(&logged, nil)), "LEGION", "")
	if err != nil {
		t.Fatalf("NewRoute with no topic: %v", err)
	}
	if route.Topic() != "" {
		t.Errorf("a route with no topic names topic %q", route.Topic())
	}
	alert := Alert{Project: "LEGION", Kind: "worker-stalled", Issue: "LEGION-3", Key: "outbox/3", Text: "stalled"}
	if err := route.Deliver(context.Background(), alert); !errors.Is(err, ErrNoTopic) {
		t.Fatalf("Deliver with no topic = %v, want ErrNoTopic", err)
	}
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("the route wrote %q, want JSON entries: %v", logged.String(), err)
		}
		entries = append(entries, entry)
	}
	if len(entries) != 2 || entries[0]["msg"] != Message || entries[0]["level"] != "WARN" {
		t.Fatalf("the route wrote %v, want the alert line and then one more line", entries)
	}
	want := map[string]any{"level": "ERROR", "msg": NoRecipientMessage, "project": "LEGION", "kind": "worker-stalled",
		"issue": "LEGION-3", "key": "outbox/3", "variable": TopicVariable}
	for key, value := range want {
		if entries[1][key] != value {
			t.Errorf("the line after the alert line has %s %v, want %v", key, entries[1][key], value)
		}
	}
	var none *Route
	if err := none.Deliver(context.Background(), alert); !errors.Is(err, ErrNoTopic) {
		t.Fatalf("Deliver on a nil route = %v, want ErrNoTopic", err)
	}
}

func TestATopicThatIsNoTopicsFullNameIsRefused(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{"legion-alerts", "projects/scratch-project/topics/", "projects//topics/alerts",
		"projects/scratch-project/subscriptions/alerts", " projects/scratch-project/topics/alerts"} {
		if _, err := NewRoute(context.Background(), slog.New(slog.NewJSONHandler(io.Discard, nil)), "LEGION", topic); err == nil ||
			!strings.Contains(err.Error(), TopicVariable) {
			t.Errorf("NewRoute(%q) = %v, want a refusal naming %s", topic, err, TopicVariable)
		}
	}
}
