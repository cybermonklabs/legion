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
	"strings"
	"sync"
	"testing"

	"google.golang.org/api/option"
)

// One alert is one JSON log entry at WARN whose message is Message, with the project, the kind,
// the issue, the role, the key and the whole text as fields. A role the alert names none of
// writes no field. The control is a logger that drops WARN, which writes nothing, so the test
// reads nothing it did not write.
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
		Alert{Project: "LEGION", Kind: "workflow-run-failed", Issue: "LEGION", Key: "run/acme/gadgets/1/1", Text: "nightly failed"})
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

// fakeTopics is a stand-in for Pub/Sub's REST API that keeps each message a publish to one topic
// carries, decoded, and answers each publish with status (200 by default).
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

// routeTo is a route of project LEGION whose topic is topic on server, with no credential.
func routeTo(t *testing.T, logged *bytes.Buffer, server *httptest.Server, topic string) *Route {
	t.Helper()
	route, err := NewRoute(context.Background(), slog.New(slog.NewJSONHandler(logged, nil)), "LEGION", topic,
		option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

// A route with a topic writes the alert line and publishes the alert to the topic once, in the
// shape agent-infra's alert sink reads from a program (origin agent-infra, level notification, a
// subject and a link, which the sink needs before it posts a line), with the daemon as the program,
// the key under the project, state firing, the kind, issue, role and detail as the summary, and
// the whole text as the instructions. An alert with a URL uses it as the link; one without uses
// alertsPage. An alert of no role names none.
func TestARouteWithATopicPublishesTheAlertAsTheSinksProgramNotification(t *testing.T) {
	t.Parallel()
	topics := &fakeTopics{}
	server := httptest.NewServer(topics)
	defer server.Close()
	var logged bytes.Buffer
	route := routeTo(t, &logged, server, "projects/scratch-project/topics/alerts-to-slack")
	const runURL = "https://github.com/acme/gadgets/actions/runs/41"
	text := "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure: " + runURL
	if err := route.Deliver(context.Background(), Alert{Project: "LEGION", Kind: "workflow-run-failed", Issue: "LEGION",
		Detail: "acme/gadgets/nightly.yaml", URL: runURL, Key: "run/acme/gadgets/41/1", Text: text}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if err := route.Deliver(context.Background(), Alert{Project: "LEGION", Kind: "provider-errors", Issue: "LEGION-208",
		Role: "planner", Key: "outbox/7", Text: "the model answered 529 six turns in a row"}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	paths, messages := topics.published()
	if want := "POST /v1/projects/scratch-project/topics/alerts-to-slack:publish"; len(paths) != 2 || paths[0] != want || paths[1] != want {
		t.Fatalf("the route sent %v, want two publishes, each %s", paths, want)
	}
	for i, want := range []map[string]string{
		{"origin": "agent-infra", "level": "notification", "subject": "Legion daemon of LEGION: workflow-run-failed on LEGION: acme/gadgets/nightly.yaml",
			"url": runURL, "program": "Legion daemon of LEGION", "key": "legion/LEGION/run/acme/gadgets/41/1",
			"state": "firing", "summary": "workflow-run-failed on LEGION: acme/gadgets/nightly.yaml", "instructions": text},
		{"origin": "agent-infra", "level": "notification", "subject": "Legion daemon of LEGION: provider-errors on LEGION-208, role planner",
			"url": alertsPage, "program": "Legion daemon of LEGION", "key": "legion/LEGION/outbox/7",
			"state": "firing", "summary": "provider-errors on LEGION-208, role planner", "instructions": "the model answered 529 six turns in a row"},
	} {
		var got map[string]string
		if err := json.Unmarshal(messages[i], &got); err != nil {
			t.Fatalf("message %d is %q, want one JSON object of strings: %v", i, messages[i], err)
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
	if lines := strings.Count(logged.String(), `"msg":"`+Message+`"`); lines != 2 {
		t.Errorf("the route wrote %d alert lines, want one for each alert: %s", lines, logged.String())
	}
}

func TestARoutePublishesOneNoticeIDForRepeatedSends(t *testing.T) {
	t.Parallel()
	topics := &fakeTopics{}
	server := httptest.NewServer(topics)
	defer server.Close()
	var logged bytes.Buffer
	route := routeTo(t, &logged, server, "projects/scratch-project/topics/alerts-to-slack")

	alert := Alert{Project: "INFRA", Kind: "notice-fallback", Issue: "INFRA-27",
		Key: "/notice/42/fallback", OncePerNotice: true}
	texts := []string{"first fallback event", "second fallback event"}
	for _, text := range texts {
		alert.Text = text
		if err := route.Deliver(context.Background(), alert); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
	}
	paths, messages := topics.published()
	const wantPath = "POST /v1/projects/scratch-project/topics/alerts-to-slack:publish"
	if len(paths) != 2 || paths[0] != wantPath || paths[1] != wantPath || len(messages) != 2 {
		t.Fatalf("got paths %v and %d messages, want two publishes to %s", paths, len(messages), wantPath)
	}
	const wantID = "legion/LEGION/notice/42/fallback"
	for i, message := range messages {
		var got map[string]string
		if err := json.Unmarshal(message, &got); err != nil {
			t.Fatalf("message %d is %q, want one JSON object of strings: %v", i, message, err)
		}
		if got["key"] != wantID || got["instructions"] != texts[i] {
			t.Errorf("message %d has key %q and instructions %q, want %q and %q", i, got["key"], got["instructions"], wantID, texts[i])
		}
		if got["once_id"] != wantID {
			t.Errorf("message %d has once_id %q, want %q", i, got["once_id"], wantID)
		}
	}
}

// A publish the topic refuses is the route's error, naming the topic, so the caller tries the
// alert again rather than lose it; the alert line is written all the same. The control is the
// same route on a topic that takes it, which answers no error.
func TestAPublishTheTopicRefusesIsTheRoutesError(t *testing.T) {
	t.Parallel()
	topics := &fakeTopics{status: http.StatusForbidden}
	server := httptest.NewServer(topics)
	defer server.Close()
	var logged bytes.Buffer
	route := routeTo(t, &logged, server, "projects/scratch-project/topics/alerts-to-slack")
	alert := Alert{Project: "LEGION", Kind: "session-store-fault", Issue: "LEGION-9", Key: "outbox/9", Text: "the session store could not be asked"}
	err := route.Deliver(context.Background(), alert)
	if err == nil || !strings.Contains(err.Error(), "projects/scratch-project/topics/alerts-to-slack") {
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

// A route with no topic, a deployment that names none, writes the alert line and publishes
// nothing, so the alert reaches no person: Deliver answers ErrNoTopic, never success, and writes a
// line at ERROR after the alert line that names the alert and TopicVariable. A nil route answers
// the same. The control is the route with a topic
// (TestARouteWithATopicPublishesTheAlertAsTheSinksProgramNotification), which answers nil.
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

// A topic that is not a Pub/Sub topic's full name, projects/<project>/topics/<topic>, is refused
// when the route is made, so a daemon given a wrong value stops at boot rather than lose every
// alert to a publish that cannot succeed.
func TestATopicThatIsNoTopicsFullNameIsRefused(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{"alerts-to-slack", "projects/scratch-project/topics/", "projects//topics/alerts",
		"projects/scratch-project/subscriptions/alerts", " projects/scratch-project/topics/alerts"} {
		if _, err := NewRoute(context.Background(), slog.New(slog.NewJSONHandler(io.Discard, nil)), "LEGION", topic); err == nil ||
			!strings.Contains(err.Error(), TopicVariable) {
			t.Errorf("NewRoute(%q) = %v, want a refusal naming %s", topic, err, TopicVariable)
		}
	}
}
