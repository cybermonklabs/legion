package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The GitHub route hands the settler the X-GitHub-Delivery of each POST it answers 2xx, whether the
// handler wrote a status or only a body, and of nothing else: not a POST it refused, nor a GET,
// nor a delivery on another route. The handler's answer reaches the caller as it wrote it. Fails if
// the wrapper settles a delivery the route did not accept, which would close a redelivery's record
// that GitHub will log as failed, or misses one it accepted.
func TestTheGitHubRouteHandsTheSettlerOnlyTheDeliveriesItAccepted(t *testing.T) {
	t.Parallel()
	answer := func(w http.ResponseWriter, r *http.Request) {
		switch status := r.Header.Get("X-Test-Status"); status {
		case "":
			_, _ = w.Write([]byte("ok"))
		default:
			var code int
			_, _ = fmt.Sscan(status, &code)
			w.WriteHeader(code)
		}
	}
	route := func(path string) webhookRoute {
		return webhookRoute{path, func(webhook.Publisher, webhook.CILane, *cistore.Store, webhook.MergeStateObserver, func(context.Context, string) (bool, error), *webhook.RepeatGuard, ...webhook.GitHubOption) http.Handler {
			return http.HandlerFunc(answer)
		}}
	}
	var settled []string
	hooks := settleAccepted([]webhookRoute{route(githubWebhookPath), route("/webhook/slack")}, func(guid string) { settled = append(settled, guid) })
	handlers := map[string]http.Handler{}
	for _, hook := range hooks {
		handlers[hook.path] = hook.handler(nil, nil, nil, nil, nil, nil)
	}
	for _, row := range []struct {
		name, method, path, status string
		want                       int
		settles                    bool
	}{
		{name: "a POST answered with a body alone", method: http.MethodPost, path: githubWebhookPath, want: http.StatusOK, settles: true},
		{name: "a POST answered 202", method: http.MethodPost, path: githubWebhookPath, status: "202", want: http.StatusAccepted, settles: true},
		{name: "control: a POST answered 503", method: http.MethodPost, path: githubWebhookPath, status: "503", want: http.StatusServiceUnavailable},
		{name: "control: a POST answered 401", method: http.MethodPost, path: githubWebhookPath, status: "401", want: http.StatusUnauthorized},
		{name: "control: a GET answered 200", method: http.MethodGet, path: githubWebhookPath, want: http.StatusOK},
		{name: "control: a POST on Slack's route", method: http.MethodPost, path: "/webhook/slack", want: http.StatusOK},
	} {
		settled = nil
		guid := "guid-" + strings.ReplaceAll(row.name, " ", "-")
		request := httptest.NewRequest(row.method, row.path, strings.NewReader("{}"))
		request.Header.Set("X-GitHub-Delivery", guid)
		if row.status != "" {
			request.Header.Set("X-Test-Status", row.status)
		}
		recorder := httptest.NewRecorder()
		handlers[row.path].ServeHTTP(recorder, request)
		if recorder.Code != row.want {
			t.Errorf("%s: the route answered %d, want %d", row.name, recorder.Code, row.want)
		}
		if want := row.settles; (len(settled) == 1 && settled[0] == guid) != want || (!want && len(settled) != 0) {
			t.Errorf("%s: the settler was handed %v, want %s", row.name, settled, map[bool]string{true: guid, false: "nothing"}[want])
		}
	}
}

// The settler never holds up the route that hands it a delivery: with its queue full and nothing
// draining it, as when the bucket stops answering, each further delivery is dropped at once, and
// the settler logs one WARN line naming the first drop rather than one a delivery. Then a run
// whose bucket cannot be opened logs one WARN line, at most once a minute, and goes on to the next
// delivery. Fails if accepted blocks once the queue is full, which would hold every delivery's
// answer behind the bucket, or if either line is logged once a delivery.
func TestTheSettlerNeverHoldsUpTheRoute(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	settler := newRedeliverySettler("", slog.New(slog.NewTextHandler(logs, nil)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range redeliverySettleQueue + 5 {
			settler.accepted(fmt.Sprintf("guid-queued-%d", i))
		}
	}()
	testwait.Receive(t, "the route to hand the settler more deliveries than its queue holds", done)
	if full := strings.Count(logs.String(), "webhook redelivery settle queue full"); full != 1 {
		t.Fatalf("the settler logged its queue full %d times for 5 deliveries dropped, want once:\n%s", full, logs)
	}

	ctx, cancel := context.WithCancel(t.Context())
	opens := make(chan struct{}, redeliverySettleQueue+5)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		settler.run(ctx, func(context.Context) (bus.KeyValue, error) {
			opens <- struct{}{}
			return bus.KeyValue{}, errors.New("NATS is not connected")
		})
	}()
	for range 3 {
		testwait.Receive(t, "the settler to try the bucket for the next delivery", opens)
	}
	cancel()
	testwait.Receive(t, "the settler to stop with its context", stopped)
	if failed := strings.Count(logs.String(), "webhook redelivery not settled from its event"); failed != 1 {
		t.Fatalf("the settler logged %d failures for three deliveries it could not settle within a minute, want one line:\n%s", failed, logs)
	}
}

// A listener with ENVOY_WEBHOOK_REDELIVERY=on and the GitHub route closes the open redelivery
// record of each delivery its route accepts: the bucket holds a record awaiting the answer to a
// redelivery request, and once the route answers that GUID's delivery 200, the record is delivered
// with settled_by "event" (checkpoint settled). The gate stays closed, so the sweep sends GitHub
// nothing and closes nothing itself. Two controls stay open: a record whose delivery the route
// refused 401 for a wrong signature, posted first, and a record whose delivery never came
// (checkpoint left-open). Fails if the listener settles nothing from its route, which leaves every
// redelivery to a read of GitHub's OK attempts, or settles a delivery it did not accept.
func TestTheListenerSettlesARedeliveryItsRouteAccepts(t *testing.T) {
	t.Parallel()
	const clientID = "Iv1.listener-settle"
	key, pem := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	uri := testnats.URL(t)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "webhook-redelivery-settle",
		append([]string{
			webhookRedeliveryEnv + "=on",
			webhookRedeliveryClientIDEnv + "=" + clientID,
			webhookRedeliveryKeyEnv + "=" + base64.StdEncoding.EncodeToString([]byte(pem)),
			webhookRedeliveryAPIBaseEnv + "=" + github.URL(),
		}, githubWebhookEnv...)...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)
	testwait.Until(t, "a sweep to open the bucket and find the gate closed", func() (string, bool) {
		output := listener.Output.String()
		return output, strings.Contains(output, sweepGateClosedLine)
	})

	conn, err := natsgo.Connect(uri, natsgo.Name("listener-test-webhook-redelivery-settle"))
	if err != nil {
		t.Fatalf("connect the test's client: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := js.KeyValue(bus.WebhookRedeliveryBucket)
	if err != nil {
		t.Fatalf("look up the redelivery bucket the listener made: %v", err)
	}
	const accepted, refused, unsent = "guid-settle-accepted", "guid-settle-refused", "guid-settle-unsent"
	requested := time.Now().UTC().Format(time.RFC3339Nano)
	for i, guid := range []string{accepted, refused, unsent} {
		awaiting := fmt.Sprintf(`{"attempts":1,"refusals":0,"last_attempt_at":%q,"awaiting":%q,"delivery":{"id":%d,"guid":%q,"event":"push","status_code":503}}`,
			requested, requested, 101+i, guid)
		if _, err := state.Put("guid."+guid, []byte(awaiting)); err != nil {
			t.Fatalf("write the awaiting record of %s: %v", guid, err)
		}
	}
	read := func(guid string) (map[string]any, string) {
		entry, err := state.Get("guid." + guid)
		if err != nil {
			t.Fatalf("read the record of %s: %v", guid, err)
		}
		var record map[string]any
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode the record of %s: %v: %s", guid, err, entry.Value())
		}
		return record, string(entry.Value())
	}

	secret := githubWebhookSecret(t)
	body := []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("b", 40) + `","before":"` + strings.Repeat("a", 40) + `",` +
		`"pusher":{"name":"example-author"},"sender":{"login":"example-author","type":"User"},` +
		`"repository":{"name":"settle","owner":{"login":"acme"},"full_name":"acme/settle"}}`)
	addr := fmt.Sprintf("127.0.0.1:%d", listener.port)
	wrong := githubHeaders(secret+"-wrong", refused, body)
	if answer := postWebhook(t, testwait.Context(t), addr, githubWebhookPath, wrong, body); answer.status != http.StatusUnauthorized {
		t.Fatalf("the delivery signed with the wrong secret was answered %d %s, want 401", answer.status, answer.body)
	}
	if answer := postWebhook(t, testwait.Context(t), addr, githubWebhookPath, githubHeaders(secret, accepted, body), body); answer.status != http.StatusOK {
		t.Fatalf("the redelivered push was answered %d %s, want 200", answer.status, answer.body)
	}

	testwait.Until(t, "checkpoint settled: the listener to close the accepted delivery's record from its event", func() (string, bool) {
		record, value := read(accepted)
		return value, record["delivered"] == true && record["settled_by"] == "event"
	})
	for _, guid := range []string{refused, unsent} {
		if record, value := read(guid); record["delivered"] != nil || record["settled_by"] != nil {
			t.Errorf("checkpoint left-open: the record of %s, whose delivery the route did not accept, is %s, want it open", guid, value)
		}
	}
}

// githubWebhookSecret is the webhook secret githubWebhookEnv gives the listener, which signs the
// deliveries the test posts.
func githubWebhookSecret(t testing.TB) string {
	t.Helper()
	for _, setting := range githubWebhookEnv {
		if value, ok := strings.CutPrefix(setting, "ENVOY_GITHUB_WEBHOOK_SECRET="); ok {
			return value
		}
	}
	t.Fatal("githubWebhookEnv names no ENVOY_GITHUB_WEBHOOK_SECRET")
	return ""
}
