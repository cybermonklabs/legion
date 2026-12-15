package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// webhookTestSecret signs every delivery these tests send, on every route.
const webhookTestSecret = "webhook-test-secret"

// serveWebhookRoutes serves every webhook route the listener takes (webhook.Providers) on the
// listener's HTTP server, behind an open webhook gate (openWebhooks), and returns its address,
// publisher and refusal counters. It hands webhookRoutes the parsed configuration itself, so the
// tests need not set the process environment and run beside each other; a provider the table
// adds and this helper does not configure fails the helper, so no route goes unserved here.
func serveWebhookRoutes(t *testing.T, bodyBudget int64, opts ...webhook.HandlerOption) (string, *slowBodyPublisher, *metrics.Registry) {
	t.Helper()
	for _, provider := range webhook.Providers() {
		switch provider.Name {
		case "github", "slack":
		default:
			t.Fatalf("serveWebhookRoutes configures no %q route, which webhook.Providers lists: give it the provider's configuration", provider.Name)
		}
	}
	cfg := &webhook.WebhookConfig{
		BodyBudget: bodyBudget,
		GitHub:     &webhook.GitHubWebhook{Secret: webhookTestSecret, MentionTrigger: "@legion", VerdictAppID: "1"},
		Slack:      &webhook.SlackWebhook{Secret: webhookTestSecret},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := newStartingGate("webhook", logging.NewWithWriter("test", io.Discard))
	refusals := metrics.New()
	hooks := webhookRoutes(cfg, refusals.NewCounter(webhookBodyRefusedMetric, "test"), refusals.NewCounter(webhookCILaneMetric, "test"), nil, opts...)
	mux := http.NewServeMux()
	for _, hook := range hooks {
		mux.Handle(hook.path, gate)
	}
	publisher := &slowBodyPublisher{}
	openWebhooks(gate, hooks, publisher, publisher, nil)
	server := newHTTPServer(mux, 10*time.Second)
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().String(), publisher, refusals
}

// webhookAnswer is what a route answered one delivery.
type webhookAnswer struct {
	status     int
	retryAfter string
	body       string
}

// postWebhook sends body to path with headers and returns the answer.
func postWebhook(t *testing.T, ctx context.Context, addr, path string, headers map[string]string, body []byte) webhookAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST %s answer: %v", path, err)
	}
	return webhookAnswer{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), body: string(answer)}
}

func hmacHex(secret string, parts ...string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	for _, part := range parts {
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// slackHeaders are the headers Slack sends with body, signed with secret at timestamp.
func slackHeaders(secret string, timestamp time.Time, body []byte) map[string]string {
	ts := strconv.FormatInt(timestamp.Unix(), 10)
	return map[string]string{
		"Content-Type":              "application/json",
		"X-Slack-Request-Timestamp": ts,
		"X-Slack-Signature":         "v0=" + hmacHex(secret, "v0:", ts, ":", string(body)),
	}
}

// githubHeaders are the headers GitHub sends with a push delivery whose body secret signed.
func githubHeaders(secret, delivery string, body []byte) map[string]string {
	return map[string]string{
		"X-GitHub-Delivery":   delivery,
		"X-GitHub-Event":      "push",
		"X-Hub-Signature-256": "sha256=" + hmacHex(secret, string(body)),
	}
}

// Every route that takes a body from outside the listener checks its sender's signature on the
// bytes before it parses them, so a body that is not JSON and is not signed is a 401, never the
// 400 its JSON decode would answer. The signed rows are the control: the same body signed reaches
// the decode and is refused there as invalid JSON, so a 401 says the signature check came first.
func TestAnUnsignedWebhookBodyIsRefusedBeforeItIsParsed(t *testing.T) {
	t.Parallel()
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	addr, publisher, _ := serveWebhookRoutes(t, webhook.DefaultBodyBudget, webhook.WithSlackClock(slackClock))
	notJSON := []byte("this is not JSON {")
	zeros := strings.Repeat("0", 64)
	now := slackClock.Now()
	for _, tc := range []struct {
		name    string
		path    string
		headers map[string]string
		want    int
	}{
		{name: "slack, a wrong signature", path: "/webhook/slack", want: http.StatusUnauthorized, headers: map[string]string{
			"X-Slack-Request-Timestamp": strconv.FormatInt(now.Unix(), 10), "X-Slack-Signature": "v0=" + zeros}},
		{name: "slack, no signature", path: "/webhook/slack", want: http.StatusUnauthorized},
		{name: "github, a wrong signature", path: "/webhook/github", want: http.StatusUnauthorized, headers: map[string]string{
			"X-GitHub-Delivery": "d-unsigned", "X-GitHub-Event": "push", "X-Hub-Signature-256": "sha256=" + zeros}},
		{name: "github, no signature", path: "/webhook/github", want: http.StatusUnauthorized, headers: map[string]string{
			"X-GitHub-Delivery": "d-unsigned", "X-GitHub-Event": "push"}},
		{name: "control: slack, signed", path: "/webhook/slack", want: http.StatusBadRequest, headers: slackHeaders(webhookTestSecret, now, notJSON)},
		{name: "control: github, signed", path: "/webhook/github", want: http.StatusBadRequest, headers: githubHeaders(webhookTestSecret, "d-signed", notJSON)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := postWebhook(t, testwait.Context(t), addr, tc.path, tc.headers, notJSON)
			t.Logf("%s answered %d %q", tc.path, answer.status, strings.TrimSpace(answer.body))
			if answer.status != tc.want {
				t.Errorf("status = %d %q, want %d", answer.status, strings.TrimSpace(answer.body), tc.want)
			}
		})
	}
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	if len(publisher.published) != 0 {
		t.Fatalf("published %d envelopes from bodies that are not JSON, want none", len(publisher.published))
	}
}

// Slack signs its url_verification handshake as it signs every request, and its documentation
// says to verify the request before answering the challenge
// (https://docs.slack.dev/reference/events/url_verification). So the route answers the challenge
// only to a handshake whose signature checks, and anyone else who sends one gets a 401 that does
// not carry the challenge.
func TestSlackURLVerificationIsAnsweredOnlyOnceItsSignatureChecks(t *testing.T) {
	t.Parallel()
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	addr, _, _ := serveWebhookRoutes(t, webhook.DefaultBodyBudget, webhook.WithSlackClock(slackClock))
	const challenge = "challenge-3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P"
	handshake := []byte(`{"token":"Jhj5dZrVaK7ZwHHjRyZWjbDl","challenge":"` + challenge + `","type":"url_verification"}`)
	now := slackClock.Now()
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{name: "unsigned", want: http.StatusUnauthorized},
		{name: "signed with another secret", headers: slackHeaders("another-secret", now, handshake), want: http.StatusUnauthorized},
		{name: "signed ten minutes ago", headers: slackHeaders(webhookTestSecret, now.Add(-10*time.Minute), handshake), want: http.StatusUnauthorized},
		{name: "signed 301 seconds ago", headers: slackHeaders(webhookTestSecret, now.Add(-301*time.Second), handshake), want: http.StatusUnauthorized},
		{name: "control: signed", headers: slackHeaders(webhookTestSecret, now, handshake), want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := postWebhook(t, testwait.Context(t), addr, "/webhook/slack", tc.headers, handshake)
			t.Logf("answered %d %q", answer.status, strings.TrimSpace(answer.body))
			if answer.status != tc.want {
				t.Fatalf("status = %d %q, want %d", answer.status, strings.TrimSpace(answer.body), tc.want)
			}
			if tc.want != http.StatusOK {
				if strings.Contains(answer.body, challenge) {
					t.Fatalf("the refusal %q carries the challenge", answer.body)
				}
				return
			}
			var echoed struct {
				Challenge string `json:"challenge"`
			}
			if err := json.Unmarshal([]byte(answer.body), &echoed); err != nil || echoed.Challenge != challenge {
				t.Fatalf("answer %q, want the challenge %q echoed (%v)", answer.body, challenge, err)
			}
		})
	}
}

// holdGitHubBody opens a GitHub delivery to addr that declares a body of 1 MiB, sends sent bytes
// of it and then sends nothing more, as a sender that stalls does, and returns its connection. The
// test closes the connection to end the delivery.
func holdGitHubBody(t *testing.T, addr string, sent int) net.Conn {
	t.Helper()
	conn, _ := startWebhookPOST(t, addr, "/webhook/github", map[string]string{
		"Content-Type":        "application/json",
		"X-GitHub-Delivery":   "d-holder",
		"X-GitHub-Event":      "push",
		"X-Hub-Signature-256": "sha256=00",
	}, 1<<20, bytes.Repeat([]byte("x"), sent))
	return conn
}

// The listener reads every webhook route's bodies against one budget
// (ENVOY_WEBHOOK_BODY_BUDGET). Here a GitHub sender has sent four times a 16 KiB budget of a body
// and stalled, holding the budget past its limit, so a signed Slack event waits its route's room
// wait for room and is answered 503 with Retry-After, and publishes nothing. Once the GitHub
// sender goes away its delivery ends and gives its room back, and the same Slack event is
// published.
func TestEveryWebhookRouteReadsAgainstTheListenersOneBodyBudget(t *testing.T) {
	t.Parallel()
	const budget = 16 << 10
	const roomWait = 10 * time.Millisecond
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	addr, publisher, refusals := serveWebhookRoutes(t, budget,
		webhook.WithSlackRoomWait(roomWait), webhook.WithSlackClock(slackClock))
	holder := holdGitHubBody(t, addr, 4*budget)

	// The sender's bytes reach the budget a moment after they are written, so a signed Slack
	// request that publishes nothing (an app_rate_limited notice) is sent until one is refused.
	notice := []byte(`{"type":"app_rate_limited","team_id":"T01234567","minute_rate_limited":1518467820}`)
	ctx := testwait.Context(t)
	probe := testwait.Until(t, "a Slack probe to be refused while a GitHub delivery holds the shared body budget", func() (webhookAnswer, bool) {
		answer := postWebhook(t, ctx, addr, "/webhook/slack", slackHeaders(webhookTestSecret, slackClock.Now(), notice), notice)
		return answer, answer.status != http.StatusOK
	})
	wantWebhookBodyRefusal(t, "Slack probe", probe)

	event := []byte(slackEvent("Ev-behind-a-full-budget", "hello"))
	refused := postWebhook(t, ctx, addr, "/webhook/slack", slackHeaders(webhookTestSecret, slackClock.Now(), event), event)
	wantWebhookBodyRefusal(t, "Slack event", refused)

	scrape := httptest.NewRecorder()
	refusals.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := webhookBodyRefusedMetric + `{path="/webhook/slack"} 2`; !strings.Contains(scrape.Body.String(), want) {
		t.Fatalf("the listener's metrics read\n%s\nwant a line %s: the probe's and the event's refusals on Slack", scrape.Body.String(), want)
	}
	publisher.mu.Lock()
	refusedPublished := len(publisher.published)
	publisher.mu.Unlock()
	if refusedPublished != 0 {
		t.Fatalf("published %d envelopes from refused events, want none", refusedPublished)
	}

	_ = holder.Close()
	testwait.Until(t, "Slack to answer 200 after the stalled GitHub delivery releases its room", func() (webhookAnswer, bool) {
		served := postWebhook(t, ctx, addr, "/webhook/slack", slackHeaders(webhookTestSecret, slackClock.Now(), event), event)
		return served, served.status == http.StatusOK
	})
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	if len(publisher.published) == 0 {
		t.Fatal("the served Slack event published nothing")
	}
}

// This response identifies errNoRoom, not a failed publish or an interrupted body read.
func wantWebhookBodyRefusal(t *testing.T, delivery string, answer webhookAnswer) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable || answer.retryAfter == "" || answer.body != "webhook body budget full\n" {
		t.Fatalf("%s: status %d, Retry-After %q, body %q; want the body-room refusal (503 with Retry-After)",
			delivery, answer.status, answer.retryAfter, answer.body)
	}
}

// The listener states its webhook body budget at its start, the setting's value or the default,
// and refuses to start on a value that is not a positive whole number of bytes, naming the
// variable. Each start names a NATS server that is not there, and the budget line comes before
// the listener dials it, so the rows start the listener as is (startListenerProcessAsIs): there
// is no server to provision.
func TestTheListenerStatesItsWebhookBodyBudgetAtItsStart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	t.Run("set", func(t *testing.T) {
		listener := startListenerProcessAsIs(t, binary, "nats://"+testport.Refused(t), "body-budget-set", "ENVOY_WEBHOOK_BODY_BUDGET=1048576")
		listener.WaitForOutput(t, "listener webhook body budget: 1048576 bytes (1.0 MiB) held at once across every webhook route")
	})
	t.Run("unset", func(t *testing.T) {
		listener := startListenerProcessAsIs(t, binary, "nats://"+testport.Refused(t), "body-budget-unset")
		listener.WaitForOutput(t, "listener webhook body budget: 67108864 bytes (64.0 MiB) held at once across every webhook route")
	})
	t.Run("refused", func(t *testing.T) {
		cmd := exec.Command(binary)
		cmd.Env = []string{
			"PORT=0",
			"ENVOY_LISTEN_HOST=127.0.0.1",
			"ENVOY_MACHINE_ID=body-budget-refused",
			"NATS_URLS=nats://" + testport.Refused(t),
			"ENVOY_API_TOKEN=" + listenerTestToken,
			"ENVOY_WEBHOOK_BODY_BUDGET=64MiB",
		}
		process := refusedStart(t, cmd)
		if output := process.Output.String(); !strings.Contains(output, `invalid ENVOY_WEBHOOK_BODY_BUDGET "64MiB"`) {
			t.Fatalf("the refused start's output does not name the setting and its value:\n%s", output)
		}
	})
}

// With every webhook provider the listener takes enabled (webhook.Providers, the table
// ENVOY_WEBHOOKS reads), /webhook/ghostwispr answers 404 and publishes nothing. A ghostwispr
// provider listed in that table, with its route, answers that path itself and fails this test.
// The GitHub and Slack routes are the control: they are served and open, and answer an unsigned
// body 401, so the 404 is the path's own answer.
func TestWithEveryWebhookProviderEnabledGhostWisprAnswers404(t *testing.T) {
	t.Parallel()
	addr, publisher, _ := serveWebhookRoutes(t, webhook.DefaultBodyBudget)
	ctx := testwait.Context(t)
	summary := []byte(`{"event_type":"summary_ready","payload":{"session_id":"20261128090000","type":"summary_ready"}}`)
	for _, tc := range []struct {
		name    string
		path    string
		headers map[string]string
		want    int
	}{
		{name: "ghostwispr", path: "/webhook/ghostwispr", want: http.StatusNotFound},
		{name: "control: github, unsigned", path: "/webhook/github", want: http.StatusUnauthorized, headers: map[string]string{
			"X-GitHub-Delivery": "d-unsigned", "X-GitHub-Event": "push"}},
		{name: "control: slack, unsigned", path: "/webhook/slack", want: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := postWebhook(t, ctx, addr, tc.path, tc.headers, summary)
			t.Logf("%s answered %d %q", tc.path, answer.status, strings.TrimSpace(answer.body))
			if answer.status != tc.want {
				t.Errorf("status = %d %q, want %d", answer.status, strings.TrimSpace(answer.body), tc.want)
			}
		})
	}
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	if len(publisher.published) != 0 {
		t.Fatalf("published %d envelopes, want none", len(publisher.published))
	}
}

// ENVOY_WEBHOOKS names the webhook routes the listener serves, and ghostwispr is none of them. A
// listener started with ENVOY_WEBHOOKS=github,slack,ghostwispr, with every secret the GitHub and
// Slack routes read set beside it, refuses its start with a line that names ghostwispr, and serves
// nothing. The control is the same start without ghostwispr, which serves.
func TestTheListenerRefusesAGhostWisprWebhookAtItsStart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	secrets := []string{
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + webhookTestSecret,
		"ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_SLACK_SIGNING_SECRET=" + webhookTestSecret,
	}
	t.Run("refused", func(t *testing.T) {
		cmd := exec.Command(binary)
		cmd.Env = append([]string{
			"PORT=0",
			"ENVOY_LISTEN_HOST=127.0.0.1",
			"ENVOY_MACHINE_ID=ghostwispr-webhook-refused",
			"NATS_URLS=nats://" + testport.Refused(t),
			"ENVOY_API_TOKEN=" + listenerTestToken,
			"ENVOY_WEBHOOKS=github,slack,ghostwispr",
		}, secrets...)
		process := refusedStart(t, cmd)
		if output := process.Output.String(); !strings.Contains(output, `unknown webhook provider "ghostwispr" in ENVOY_WEBHOOKS`) {
			t.Fatalf("the refused start's output does not name ghostwispr as a webhook the listener does not know:\n%s", output)
		}
	})
	t.Run("control: github and slack", func(t *testing.T) {
		listener := startListenerProcessAsIs(t, binary, "nats://"+testport.Refused(t), "ghostwispr-webhook-control", append([]string{"ENVOY_WEBHOOKS=github,slack"}, secrets...)...)
		listener.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	})
}

// The recorder publishes each event through the listener's publish route, as source ghostwispr on
// notifications.ghostwispr.<session>.<kind>, under an idempotency key named by the event. The
// built listener answers the publish 200, and the resend under the same key 200 with duplicate
// true; the stream holds one copy, on the event's own subject, as source ghostwispr, under the
// dedupe key the listener mints from the idempotency key.
func TestTheRecordersGhostWisprPublishIsStoredOnce(t *testing.T) {
	t.Parallel()
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "ghostwispr-publish")
	listener.waitHealthy(t)
	testwait.Until(t, "the listener's /readyz to answer 200", func() (string, bool) {
		status, body := callListener(t, listener.port, http.MethodGet, "/readyz", "")
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(body)), status == http.StatusOK
	})

	const (
		topic          = "notifications.ghostwispr.20261128090000.summary.ready"
		idempotencyKey = "3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b"
	)
	publish := `{"source":"ghostwispr","topic":"` + topic + `",` +
		`"message":"ghostwispr summary_ready for session 20261128090000",` +
		`"payload":"{\"event_type\":\"summary_ready\",\"session_id\":\"20261128090000\",\"version\":\"1\"}",` +
		`"idempotency_key":"` + idempotencyKey + `"}`
	for _, attempt := range []struct {
		name      string
		duplicate bool
	}{
		{name: "the publish", duplicate: false},
		{name: "the resend", duplicate: true},
	} {
		status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", publish)
		t.Logf("%s answered %d %s", attempt.name, status, strings.TrimSpace(body))
		var answer struct {
			Duplicate bool `json:"duplicate"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("%s answered %d %s, which is no publish answer: %v", attempt.name, status, strings.TrimSpace(body), err)
		}
		if status != http.StatusOK || answer.Duplicate != attempt.duplicate {
			t.Fatalf("%s answered %d with duplicate %v, want 200 with duplicate %v", attempt.name, status, answer.Duplicate, attempt.duplicate)
		}
	}

	client := setupPublishTestClient(t)
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: topic})
	if err != nil {
		t.Fatalf("read the stream's copies on %s: %v", topic, err)
	}
	if stored := info.State.Subjects[topic]; stored != 1 {
		t.Fatalf("the stream holds %d copies on %s, want 1: the resend under the same idempotency key is the same event", stored, topic)
	}
	last, err := client.JS().GetLastMsg(bus.Stream, topic)
	if err != nil {
		t.Fatalf("read the copy on %s: %v", topic, err)
	}
	var stored contracts.Envelope
	if err := json.Unmarshal(last.Data, &stored); err != nil {
		t.Fatalf("decode the stored envelope %s: %v", last.Data, err)
	}
	if stored.Source != "ghostwispr" || stored.Topic != topic || stored.DedupeKey != "publish."+idempotencyKey {
		t.Fatalf("stored source %q topic %q dedupe key %q, want ghostwispr, %s and publish.%s", stored.Source, stored.Topic, stored.DedupeKey, topic, idempotencyKey)
	}
}

// The listener's GitHub route takes a signed workflow_job onto the CI lane alone: it answers 200,
// the lane is handed one envelope on the repository's notifications.ci subject whose payload is
// the body, and the listener's metrics count it stored, beside each other result at 0.
func TestTheListenersGitHubRouteTakesAWorkflowJobOntoTheCILane(t *testing.T) {
	t.Parallel()
	addr, publisher, registry := serveWebhookRoutes(t, webhook.DefaultBodyBudget)
	body := []byte(`{"action":"queued","workflow_job":{"id":1,"run_id":2,"name":"lint","status":"queued"},"repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}}}`)
	headers := githubHeaders(webhookTestSecret, "d-job", body)
	headers["X-GitHub-Event"] = contracts.GithubWorkflowJob
	if answer := postWebhook(t, testwait.Context(t), addr, "/webhook/github", headers, body); answer.status != http.StatusOK {
		t.Fatalf("the route answered %d %q, want 200", answer.status, answer.body)
	}
	publisher.mu.Lock()
	published := append([]contracts.Envelope(nil), publisher.published...)
	publisher.mu.Unlock()
	if len(published) != 1 || published[0].Topic != "notifications.ci.acme.widgets.workflow_job" || published[0].Payload != string(body) {
		t.Fatalf("published %+v, want one envelope on notifications.ci.acme.widgets.workflow_job carrying the body", published)
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{webhookCILaneMetric + `{result="stored"} 1`, webhookCILaneMetric + `{result="full"} 0`} {
		if !strings.Contains(scrape.Body.String(), want) {
			t.Errorf("the listener's metrics read\n%s\nwant a line %s", scrape.Body.String(), want)
		}
	}
}

// A PR-associated workflow is absent from the notification stream. With CI copies on, the run
// reaches the CI lane alone, so no extra wake goes to the PR; unset or off, it reaches neither.
// The publisher and the CI lane are separate fakes, so a copy sent through the publisher fails the
// test.
func TestPullRequestWorkflowReachesOnlyTheConfiguredCIStream(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	t.Setenv("ENVOY_WEBHOOKS", "github")
	t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", webhookTestSecret)
	t.Setenv("ENVOY_VERDICT_APP_ID", "1")
	body := []byte(`{"action":"completed","repository":{"full_name":"acme/widgets","owner":{"login":"acme"},"name":"widgets"},"workflow_run":{"id":9007199254740993,"run_attempt":2,"pull_requests":[{"number":7}],"name":"CI","head_branch":"feature","head_sha":"abc","status":"completed","conclusion":"failure","path":".github/workflows/ci.yml"}}`)
	for _, setting := range []string{"", "off", "on", "invalid"} {
		t.Setenv("ENVOY_GITHUB_CI_COPIES", setting)
		cfg, err := webhook.LoadWebhookConfig()
		if setting == "invalid" {
			if err == nil || !strings.Contains(err.Error(), "ENVOY_GITHUB_CI_COPIES") {
				t.Errorf("invalid CI copy setting accepted: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		registry := metrics.New()
		hooks := webhookRoutes(cfg, registry.NewCounter(webhookBodyRefusedMetric, "test"), registry.NewCounter(webhookCILaneMetric, "test"), registry.NewCounter(webhookCICopyMetric, "test"))
		notifications, lane := &slowBodyPublisher{}, &slowBodyPublisher{}
		handler := hooks[0].handler(notifications, lane, nil)
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
		for name, value := range githubHeaders(webhookTestSecret, "d-run", body) {
			req.Header.Set(name, value)
		}
		req.Header.Set("X-GitHub-Event", "workflow_run")
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, req)
		if answer.Code != http.StatusOK {
			t.Fatalf("setting %q: %d %s", setting, answer.Code, answer.Body.String())
		}
		if len(notifications.published) != 0 {
			t.Errorf("setting %q: a PR workflow reached the notification publisher: %v", setting, notifications.published)
		}
		copies := lane.published
		if setting != "on" {
			if len(copies) != 0 {
				t.Errorf("setting %q: copies are off, but the CI lane got %v", setting, copies)
			}
			continue
		}
		if len(copies) != 1 || copies[0].Topic != "notifications.ci.acme.widgets.workflow_run" ||
			copies[0].DedupeKey != "github.d-run" || copies[0].Payload != string(body) {
			t.Errorf("want the exact failed attempt on the CI lane, got %v", copies)
		}
	}
}
