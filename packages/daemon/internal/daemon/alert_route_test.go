package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type pubsubStandin struct {
	mu       sync.Mutex
	refusing bool
	attempts int
	messages []map[string]string
}

func (a *pubsubStandin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts++
	if a.refusing {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"User not authorized to perform this action.","status":"PERMISSION_DENIED"}}`))
		return
	}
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
		data, _ := base64.StdEncoding.DecodeString(message.Data)
		var notification map[string]string
		if err := json.Unmarshal(data, &notification); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.messages = append(a.messages, notification)
	}
	_, _ = w.Write([]byte(`{"messageIds":["1"]}`))
}

func (a *pubsubStandin) state() (int, []map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts, append([]map[string]string(nil), a.messages...)
}

func alertRouteTo(t *testing.T, logged *bytes.Buffer, topic *pubsubStandin) *alertline.Route {
	t.Helper()
	server := httptest.NewServer(topic)
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(context.Background(), slog.New(slog.NewJSONHandler(logged, nil)), "LEGION",
		"projects/scratch-project/topics/legion-alerts", option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

func TestAnAlertIsPublishedToTheAlertTopicAndRetriedUntilTheTopicTakesIt(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	topic := &pubsubStandin{refusing: true}
	runner.alerts = alertRouteTo(t, &logged, topic)
	notice := record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer,
		Reason: "the store refused the write of the implementer's claim"}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, clock))
	id := noticeRowID(t, runner.pool)
	createdAt := rowCreatedAt(t, runner.pool, id)

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if attempts, _ := topic.state(); attempts != 1 {
		t.Fatalf("the topic saw %d publishes, want the one the outbox tried", attempts)
	}
	if rows := outboxRows(t, runner.pool); rows != 1 {
		t.Fatalf("%d outbox rows after a refused publish, want the alert's row kept for its retry", rows)
	}

	topic.mu.Lock()
	topic.refusing = false
	topic.mu.Unlock()
	clock = clock.Add(2 * time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	_, messages := topic.state()
	if len(messages) != 1 {
		t.Fatalf("the topic took %v, want the alert once", messages)
	}
	want := map[string]string{"origin": "legion", "program": "Legion daemon of LEGION",
		"key":     "legion/LEGION/outbox/" + strconv.FormatInt(id, 10) + "/" + strconv.FormatInt(createdAt.UnixMicro(), 10),
		"state":   "firing",
		"summary": "claim-write-refused on LEGION-208, role implementer"}
	for key, value := range want {
		if messages[0][key] != value {
			t.Errorf("the published alert's %s is %q, want %q", key, messages[0][key], value)
		}
	}
	if !strings.Contains(messages[0]["instructions"], notice.Reason) {
		t.Errorf("the published alert's instructions are %q, want the reason %q whole", messages[0]["instructions"], notice.Reason)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("%d outbox rows once the topic took the alert, want none", rows)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("published to %v, want an alert to reach no controller", got)
	}
}

func TestTheAlertRouteTakesItsTopicFromTheEnvironment(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process.
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	t.Setenv(alertline.TopicVariable, "")
	t.Setenv(alertline.SNSTopicVariable, "")
	route, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION")
	if err != nil || route.Topic() != "" {
		t.Fatalf("with %s unset the route is %v with topic %q, want a route with none", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "projects/scratch-project/topics/legion-alerts")
	route, err = alertRouteFromEnvironment(context.Background(), logger, "LEGION", option.WithoutAuthentication())
	if err != nil || route.Topic() != "projects/scratch-project/topics/legion-alerts" {
		t.Fatalf("with %s set the route is %v with topic %q, want that topic", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "legion-alerts")
	if _, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION"); err == nil ||
		!strings.Contains(err.Error(), alertline.TopicVariable) {
		t.Fatalf("with %s naming no topic the route = %v, want a refusal naming the variable", alertline.TopicVariable, err)
	}
}

func TestTheAmazonAlertRouteReportsARefusalAndPublishesTheAlert(t *testing.T) {
	const topic = "arn:aws:sns:us-west-2:111122223333:legion-alerts"
	var mu sync.Mutex
	var messages []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("read SNS request: %v", err)
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		if r.Form.Get("Action") != "Publish" || r.Form.Get("TopicArn") != topic {
			t.Errorf("SNS action %q and topic %q, want Publish to %s", r.Form.Get("Action"), r.Form.Get("TopicArn"), topic)
		}
		var message map[string]string
		if err := json.Unmarshal([]byte(r.Form.Get("Message")), &message); err != nil {
			t.Errorf("decode SNS message: %v", err)
			http.Error(w, "malformed message", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		messages = append(messages, message)
		w.Header().Set("Content-Type", "text/xml")
		if len(messages) == 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>AuthorizationError</Code><Message>topic refused the publish</Message></Error></ErrorResponse>`)
			return
		}
		_, _ = io.WriteString(w, `<PublishResponse><PublishResult><MessageId>test-message</MessageId></PublishResult></PublishResponse>`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_ALERT_TOPIC", "")
	t.Setenv("LEGION_ALERT_SNS_TOPIC_ARN", topic)
	t.Setenv("AWS_ENDPOINT_URL_SNS", server.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "example-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "example-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")

	route, err := alertRouteFromEnvironment(t.Context(), slog.New(slog.NewJSONHandler(io.Discard, nil)), "LEGION")
	if err != nil {
		t.Fatalf("open the alert route: %v", err)
	}
	alert := alertline.Alert{Project: "LEGION", Kind: "claim-write-refused", Issue: "LEGION-208",
		Role: "implementer", Key: "outbox/7/1", Text: "the store refused the claim"}
	err = route.Deliver(t.Context(), alert)
	if err == nil || !strings.Contains(err.Error(), "StatusCode: 403") ||
		!strings.Contains(err.Error(), topic) || !strings.Contains(err.Error(), "AuthorizationError: topic refused the publish") {
		t.Fatalf("delivery = %v, want the SNS refusal with its service detail, HTTP status and topic", err)
	}
	if err := route.Deliver(t.Context(), alert); err != nil {
		t.Fatalf("retry an alert: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(messages) != 2 {
		t.Fatalf("SNS got %d messages, want the first attempt and its retry", len(messages))
	}
	for _, message := range messages {
		if message["origin"] != "legion" || message["key"] != "legion/LEGION/"+alert.Key || message["instructions"] != alert.Text {
			t.Errorf("SNS received %v, want a Legion notification with the original alert key and instructions", message)
		}
	}
}

func TestTheAmazonAlertRouteDoesNotExposeCredentialProcessOutput(t *testing.T) {
	// Not parallel: the SDK reads the process environment for AWS settings.
	const topic = "arn:aws:sns:us-west-2:111122223333:legion-alerts"
	const output = "synthetic-sns-credential-process-output"
	dir := t.TempDir()
	profile, credentials, receipt := filepath.Join(dir, "config"), filepath.Join(dir, "credentials"), filepath.Join(dir, "process-ran")
	const command = `printf ran > "$LEGION_TEST_SNS_CREDENTIAL_RECEIPT" && printf '%s' '` + output + `'`
	if err := os.WriteFile(profile, []byte("[default]\ncredential_process = "+command+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentials, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the alert reached SNS despite the failed credential process")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_TEST_SNS_CREDENTIAL_RECEIPT", receipt)
	t.Setenv(alertline.TopicVariable, "")
	t.Setenv(alertline.SNSTopicVariable, topic)
	t.Setenv("AWS_CONFIG_FILE", profile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credentials)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ENDPOINT_URL_SNS", server.URL)

	now := time.Now()
	var logged bytes.Buffer
	runner, _ := routedOutbox(t, &logged, func() time.Time { return now })
	route, err := alertRouteFromEnvironment(t.Context(), runner.log, "LEGION")
	if err != nil {
		t.Fatalf("open the alert route: %v", err)
	}
	runner.alerts = route
	notice := record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer,
		Reason: "the store refused the claim"}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, now))
	id := noticeRowID(t, runner.pool)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if got, err := os.ReadFile(receipt); err != nil || string(got) != "ran" {
		t.Fatalf("credential process receipt = %q, %v, want the process to have run", got, err)
	}

	var attempts int
	var lastError string
	if err := runner.pool.QueryRow(t.Context(), "select attempts, last_error from outbox where id = $1", id).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the alert's retry row: %v", err)
	}
	if attempts != 1 {
		t.Errorf("alert attempts = %d, want one failed attempt kept for retry", attempts)
	}
	for name, text := range map[string]string{"outbox last_error": lastError, "daemon log": logged.String()} {
		if strings.Contains(text, output) {
			t.Errorf("%s contains raw credential process output", name)
		}
		if !strings.Contains(text, "publish the alert") || !strings.Contains(text, topic) {
			t.Errorf("%s lacks the publish operation and topic: %s", name, text)
		}
	}
}

func TestTheAmazonAlertRouteRefusesAmbiguousOrFIFOConfiguration(t *testing.T) {
	const topic = "arn:aws:sns:us-west-2:111122223333:legion-alerts"
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	t.Run("two destinations", func(t *testing.T) {
		t.Setenv("LEGION_ALERT_TOPIC", "projects/example-project/topics/legion-alerts")
		t.Setenv("LEGION_ALERT_SNS_TOPIC_ARN", topic)
		route, err := alertRouteFromEnvironment(t.Context(), log, "LEGION")
		if route != nil || err == nil {
			t.Fatalf("configured both destinations: route = %v, error = %v", route, err)
		}
	})
	t.Run("FIFO topic", func(t *testing.T) {
		t.Setenv("LEGION_ALERT_TOPIC", "")
		t.Setenv("LEGION_ALERT_SNS_TOPIC_ARN", topic+".fifo")
		route, err := alertRouteFromEnvironment(t.Context(), log, "LEGION")
		if route != nil || err == nil {
			t.Fatalf("configured a FIFO topic: route = %v, error = %v", route, err)
		}
	})
}
