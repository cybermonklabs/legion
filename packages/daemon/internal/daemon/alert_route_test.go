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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// pubsubStandin is a stand-in for Pub/Sub's REST API: it keeps the data of each message a publish
// carries, decoded, and refuses each publish while refusing is set.
type pubsubStandin struct {
	mu           sync.Mutex
	refusing     bool
	refuseStatus int
	attempts     int
	messages     []map[string]string
}

func (a *pubsubStandin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts++
	if a.refusing {
		status := a.refuseStatus
		if status == 0 {
			status = http.StatusForbidden
		}
		if status == http.StatusInternalServerError {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":500,"message":"the alert service stopped","status":"INTERNAL"}}`))
			return
		}
		w.WriteHeader(status)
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

// alertRouteTo is LEGION's alert route publishing to topic's stand-in, logging to logged.
func alertRouteTo(t *testing.T, logged io.Writer, topic *pubsubStandin) *alertline.Route {
	t.Helper()
	server := httptest.NewServer(topic)
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(context.Background(), slog.New(slog.NewJSONHandler(logged, nil)), "LEGION",
		"projects/scratch-project/topics/alerts-to-slack", option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

// noticeAlertsForTest uses the real route and an isolated Pub/Sub server.
func noticeAlertsForTest(t *testing.T, logger *slog.Logger) *alertline.Route {
	t.Helper()
	server := httptest.NewServer(&pubsubStandin{})
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(t.Context(), logger, "LEGION", "projects/scratch-project/topics/notices",
		option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	return route
}

type noticeTestOutputs struct {
	board  *noticeDispatch
	alerts *pubsubStandin
}

func captureNoticeOutputs(t *testing.T, runner *outbox) noticeTestOutputs {
	t.Helper()
	outputs := noticeTestOutputs{board: &noticeDispatch{}, alerts: &pubsubStandin{}}
	outputs.attach(t, runner)
	return outputs
}

func (c noticeTestOutputs) attach(t *testing.T, runner *outbox) {
	t.Helper()
	runner.dispatch, runner.alerts = c.board, alertRouteTo(t, &syncBuffer{}, c.alerts)
}

func (c noticeTestOutputs) requireCount(t *testing.T, issue string, want int) []string {
	t.Helper()
	posts := c.board.postsOn(issue)
	_, alerts := c.alerts.state()
	if len(posts) != want || len(alerts) != want {
		t.Fatalf("Dispatch accepted %q on %s, alert topic accepted %+v; want %d messages and %d alerts", posts, issue, alerts, want, want)
	}
	return posts
}

// A controller notice of an alert kind goes to the daemon's alert route: published once to the
// deployment's alert topic as the alert sink's program notification, keyed by its outbox row, and
// never to the controller. A topic that refuses the publish leaves the row to its retry, so the
// alert is not lost while the deployment's grant or topic is wrong; once the topic takes it, the
// row finishes. The control is the first run, whose refused publish finishes no row.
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
	want := map[string]string{"origin": "agent-infra", "program": "Legion daemon of LEGION",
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

// The daemon's alert route takes its topic from LEGION_ALERT_TOPIC: unset is a route with no topic,
// a topic's full name is the route's topic, and any other value stops the boot naming the variable,
// so a wrong value loses no alert to a publish that cannot succeed.
func TestTheAlertRouteTakesItsTopicFromTheEnvironment(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process.
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	t.Setenv(alertline.TopicVariable, "")
	route, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION")
	if err != nil || route.Topic() != "" {
		t.Fatalf("with %s unset the route is %v with topic %q, want a route with none", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "projects/scratch-project/topics/alerts-to-slack")
	route, err = alertRouteFromEnvironment(context.Background(), logger, "LEGION", option.WithoutAuthentication())
	if err != nil || route.Topic() != "projects/scratch-project/topics/alerts-to-slack" {
		t.Fatalf("with %s set the route is %v with topic %q, want that topic", alertline.TopicVariable, err, route.Topic())
	}
	t.Setenv(alertline.TopicVariable, "alerts-to-slack")
	if _, err := alertRouteFromEnvironment(context.Background(), logger, "LEGION"); err == nil ||
		!strings.Contains(err.Error(), alertline.TopicVariable) {
		t.Fatalf("with %s naming no topic the route = %v, want a refusal naming the variable", alertline.TopicVariable, err)
	}
}
