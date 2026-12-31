package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	webhookSecret      = "frozen-bus-secret"
	githubRecordWithin = 5 * time.Second
	slackWithin        = 3 * time.Second
)

type frozenWebhookBus struct {
	server *testnats.Server
	client *bus.Client
}

func newFrozenWebhookBus(t *testing.T, opts ...bus.ConnectOption) *frozenWebhookBus {
	t.Helper()
	server, uri := testnats.Start(t)
	return &frozenWebhookBus{server: server, client: connectWebhookBus(t, uri, opts...)}
}

func connectWebhookBus(t *testing.T, uri string, opts ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithReplicas(1)}, opts...)...)
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	return client
}

func (b *frozenWebhookBus) freeze(t *testing.T) {
	t.Helper()
	t.Cleanup(b.server.Freeze(t))
}

func sentOnFrozenConnection(t *testing.T, waiting string, client *bus.Client) uint64 {
	t.Helper()
	if !client.Connected() {
		t.Fatalf("%s: the client left the frozen connection before the send: nats.go found the frozen server stale and reconnects, and a send made while it reconnects waits for the connection and sends nothing", waiting)
	}
	return client.Conn.Stats().OutMsgs
}

func startWebhookDelivery(handler http.Handler, req *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		answered <- recorder
	}()
	return answered
}

func githubDelivery(event, delivery, body string) *http.Request {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

func slackDelivery(now time.Time, body string) *http.Request {
	timestamp := strconv.FormatInt(now.Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", "v0="+hmacHex(webhookSecret, "v0:", timestamp, ":", body))
	return req
}

func slackEvent(eventID, text string) string {
	return `{"type":"event_callback","event_id":"` + eventID + `","team_id":"T01234567",` +
		`"event":{"type":"message","channel":"C01234567","user":"U01234567","text":"` + text + `","ts":"1700000000.000100"}}`
}

func wantDeliveryServed(t *testing.T, route string, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ok" {
		t.Fatalf("%s with the bus answering: status %d, body %q; want 200 ok", route, recorder.Code, recorder.Body.String())
	}
}

// wantDeliveryFailed holds a delivery the silent bus failed to a 503 whose error keeps its words and
// whose code names the bus's answer: bus_unanswered for a record write that went unanswered, and
// for a publish the code publishFailureCode names.
func wantDeliveryFailed(t *testing.T, route string, recorder *httptest.ResponseRecorder, code string) {
	t.Helper()
	var refusal listenerwire.APIError
	if recorder.Code != http.StatusServiceUnavailable || json.Unmarshal(recorder.Body.Bytes(), &refusal) != nil ||
		refusal.Error != "service unavailable" || refusal.Code != code {
		t.Fatalf("%s with the bus silent: status %d, body %q; want 503 with the error %q and the code %s",
			route, recorder.Code, recorder.Body.String(), "service unavailable", code)
	}
	t.Logf("%s with the bus silent: 503 %s", route, recorder.Body.String())
}

// publishFailureCode is the code of a webhook publish that ended with err on the silent bus:
// maybe_stored once the publish went out and its acknowledgement never came (bus.ErrUnacknowledged),
// since the stream may hold it, and bus_unanswered otherwise.
func publishFailureCode(err error) string {
	if errors.Is(err, bus.ErrUnacknowledged) {
		return listenerwire.CodeMaybeStored
	}
	return listenerwire.CodeBusUnanswered
}

type observedCIRecord struct {
	webhook.CIRecorder
	run, suite chan error
}

func (r observedCIRecord) Record(ctx context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	decision, err := r.CIRecorder.Record(ctx, observation)
	r.run <- err
	return decision, err
}

func (r observedCIRecord) RecordSuite(ctx context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	decision, err := r.CIRecorder.RecordSuite(ctx, observation)
	r.suite <- err
	return decision, err
}

func (r observedCIRecord) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]cistore.HeldRecord, error) {
	heads, err := r.CIRecorder.RecordHeld(ctx, observation)
	r.run <- err
	return heads, err
}

func TestGitHubCIDeliveriesStayOnTheReadyListenerDuringRoll(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "ci-cache-roll"
	consumer := bus.ListenerDurable(machineID)
	oldClient, holder := durableHeldElsewhere(t, uri, consumer)
	logger := logging.New("test")
	gate := newStartingGate("v1", logger)
	gate.open(http.NewServeMux())
	open := func(client *bus.Client) (*listenerDeps, http.Handler, http.Handler) {
		store, err := cistore.Open(testwait.Context(t), client.Conn, logger, cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
		if err != nil {
			t.Fatalf("open the CI store: %v", err)
		}
		t.Cleanup(store.StopWatch)
		deps := &listenerDeps{client: client, ciStore: store}
		served := new(atomic.Pointer[listenerDeps])
		served.Store(deps)
		route := webhook.GitHubHandler(webhookSecret, "@legion", "", client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
		return deps, readyzHandler(gate, served), route
	}
	probe := func(ready http.Handler) readyzAnswer {
		rec := httptest.NewRecorder()
		ready.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
		return readReadyz(t, rec.Result())
	}
	bustest.Fixture(oldClient.Conn)
	old, oldReady, oldRoute := open(oldClient)
	if err := old.ciStore.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	serving := readyzAnswer{code: http.StatusOK, status: "serving"}
	if got := probe(oldReady); got != serving {
		t.Fatalf("old listener readiness = %+v, want %+v", got, serving)
	}

	proxy := testnats.StartProxy(t, uri)
	client := connectWebhookBus(t, proxy.URL())
	scan := proxy.Withhold("", `"deliver_policy":"last_per_subject"`)
	t.Cleanup(scan.Release)
	_, newReady, newRoute := open(client)
	testwait.Receive(t, "the new listener's initial CI scan request", scan.Held())
	refilling := readyzAnswer{code: http.StatusServiceUnavailable, status: "starting", err: "ci cache refilling"}
	if got := probe(newReady); got != refilling {
		t.Fatalf("new listener readiness with its scan held = %+v, want %+v", got, refilling)
	}

	rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", func(_ context.Context, msg *nats.Msg) {
		_ = msg.Ack()
	}, testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveAwaitingBinding, 10*time.Second)

	const repo = `,"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	const commit = `"head_sha":"abcdef1234567890abcdef1234567890abcdef12","pull_requests":[]`
	delivery := map[string]string{
		"check_run": `{"action":"completed","check_run":{"id":123,"name":"unit-tests","status":"completed","conclusion":"success",` +
			`"completed_at":"2026-10-26T03:00:00Z","app":{"id":15368},"check_suite":{"id":900},` + commit + `}` + repo,
		"check_suite": `{"action":"completed","check_suite":{"id":900,"status":"completed","conclusion":"success",` +
			`"updated_at":"2026-10-26T03:01:00Z","app":{"id":15368},` + commit + `}` + repo,
	}
	send := func(route http.Handler, phase string) {
		for _, event := range []string{"check_run", "check_suite"} {
			rec := httptest.NewRecorder()
			route.ServeHTTP(rec, githubDelivery(event, phase+"-"+event, delivery[event]).WithContext(t.Context()))
			if rec.Code != http.StatusOK {
				t.Errorf("%s %s answered %d %q, want 200", phase, event, rec.Code, rec.Body.String())
			}
		}
	}
	send(oldRoute, "while the CI scan is held")
	if got := probe(newReady); got != refilling {
		t.Fatalf("new listener readiness after a delivery to the old listener = %+v, want %+v", got, refilling)
	}
	scan.Release()
	testwait.Eventually(t, "the new listener to become ready", func() bool { return probe(newReady) == serving })
	if !holder.IsValid() || rig.receiver.report().State != receiveAwaitingBinding {
		t.Fatal("the old listener must still own the durable when the replacement becomes ready")
	}
	send(newRoute, "after the CI scan")
	bustest.Close(t, oldClient)
	rig.awaitState(t, receiveActive, 10*time.Second)
}

func TestAGitHubCIDeliveryAnswersAFrozenBusInsideTheRecordWait(t *testing.T) {
	t.Parallel()
	if wait := cistore.RecordWait; wait <= 0 || wait >= githubRecordWithin {
		t.Fatalf("CI store RecordWait = %s, want positive and below %s for a GitHub CI delivery", wait, githubRecordWithin)
	}
	clk := clocktest.New(time.Unix(0, 0))
	frozen := newFrozenWebhookBus(t)
	store, err := cistore.Open(testwait.Context(t), frozen.client.Conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithClock(clk))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the CI cache: %v", err)
	}
	handler := webhook.GitHubHandler(webhookSecret, "@legion", "", frozen.client, store, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	checkSuite := func(number string) string {
		return `{"action":"completed","check_suite":{"id":900,"status":"completed","conclusion":"success",` +
			`"updated_at":"2026-10-26T03:01:00Z","head_sha":"abcdef1234567890abcdef1234567890abcdef12","app":{"id":15368},` +
			`"pull_requests":[{"number":` + number + `}]},"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	}
	checkRun := `{"action":"completed","check_run":{"id":987654321,"name":"unit-tests","status":"completed","conclusion":"failure",` +
		`"completed_at":"2026-10-26T03:00:00Z","head_sha":"abcdef1234567890abcdef1234567890abcdef12","check_suite":{"id":900},` +
		`"pull_requests":[{"number":43}]},"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`

	control := startWebhookDelivery(handler, githubDelivery("check_suite", "delivery-control", checkSuite("41")).WithContext(t.Context()))
	recorder := testwait.Receive(t, "the check_suite control delivery to be served", control)
	wantDeliveryServed(t, "a check_suite delivery", recorder)

	frozen.freeze(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	records := observedCIRecord{CIRecorder: store, run: make(chan error, 1), suite: make(chan error, 1)}
	handler = webhook.GitHubHandler(webhookSecret, "@legion", "", frozen.client, records, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	sentBefore := frozen.client.Conn.Stats().OutMsgs
	due := clk.Now().Add(cistore.RecordWait)
	deliveries := []struct {
		event    string
		answered <-chan *roleBudgetResponse
		result   <-chan error
	}{
		{"check_suite", startBudgetAnswer(clk, handler, githubDelivery("check_suite", "delivery-frozen-check_suite", checkSuite("42")).WithContext(ctx)), records.suite},
		{"check_run", startBudgetAnswer(clk, handler, githubDelivery("check_run", "delivery-frozen-check_run", checkRun).WithContext(ctx)), records.run},
	}
	testwait.Until(t, "check_suite and check_run to arm RecordWait at "+due.String()+" and send their KV requests", func() (string, bool) {
		for _, delivery := range deliveries {
			select {
			case answer := <-delivery.answered:
				t.Fatalf("%s answered %d %q before its CI record wait expired", delivery.event, answer.Code, answer.Body.String())
			default:
			}
		}
		armed := clk.Armed()
		var recordWaits int
		for _, at := range armed {
			if at.Equal(due) {
				recordWaits++
			}
		}
		sent := sentOnFrozenConnection(t, "check_suite and check_run to send their KV requests", frozen.client) - sentBefore
		return fmt.Sprintf("deadlines %v, NATS requests sent %d", armed, sent), recordWaits == len(deliveries) && sent >= uint64(len(deliveries))
	})
	markBeforeBudget(t, clk, "RecordWait", due)
	clk.Set(due)
	cancel()
	for _, delivery := range deliveries {
		answer := testwait.Receive(t, delivery.event+" to answer after RecordWait", delivery.answered)
		wantAnswerAtBudget(t, delivery.event, due, answer)
		wantDeliveryFailed(t, "a "+delivery.event+" delivery", answer.ResponseRecorder, listenerwire.CodeBusUnanswered)
		err := testwait.Receive(t, delivery.event+" record error", delivery.result)
		const gaveUp = "cistore: the KV call did not answer: "
		if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), gaveUp) {
			t.Fatalf("%s record error = %v, want RecordWait to end the frozen CI store call with %s%v", delivery.event, err, gaveUp, context.DeadlineExceeded)
		}
	}
}

type observedWebhookPublish struct {
	client  *bus.Client
	started chan context.Context
	result  chan error
}

func (p observedWebhookPublish) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	p.started <- ctx
	err := p.client.PublishEachWithin(ctx, item, published)
	p.result <- err
	return err
}

func (p observedWebhookPublish) MaxPayload(ctx context.Context) (int64, bool) {
	return p.client.MaxPayload(ctx)
}

func TestTheWebhookPublishesAnswerAFrozenBusInsideTheirCallersWait(t *testing.T) {
	t.Parallel()
	if slackRoom, slackAnswer := webhook.SlackRoomWait, webhook.SlackAnswerBudget; slackRoom <= 0 || slackRoom >= slackAnswer || slackAnswer >= slackWithin {
		t.Fatalf("Slack defaults: room wait %s, answer budget %s; want 0 < room wait < answer budget < Slack's %s window",
			slackRoom, slackAnswer, slackWithin)
	}

	ackClock := bus.WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0)))
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	frozen := newFrozenWebhookBus(t, ackClock)
	comment := func(id string) string {
		return `{"action":"created","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},` +
			`"issue":{"number":7,"title":"t","html_url":"https://github.com/acme/widgets/issues/7"},` +
			`"comment":{"id":` + id + `,"body":"no mention here","html_url":"https://github.com/acme/widgets/issues/7#issuecomment-` + id + `","user":{"login":"someone","type":"User"}},` +
			`"sender":{"login":"someone","type":"User"}}`
	}

	type route struct {
		name, delivery  string
		client          *bus.Client
		handler         func(webhook.Publisher, ...webhook.HandlerOption) http.Handler
		control, frozen *http.Request
		frozenOpts      []webhook.HandlerOption
		cancelRequest   bool
	}
	routes := []route{
		{
			name: "slack", delivery: "a Slack event", client: frozen.client,
			handler: func(pub webhook.Publisher, opts ...webhook.HandlerOption) http.Handler {
				return webhook.SlackHandler(webhookSecret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
					append(opts, webhook.WithSlackClock(slackClock))...)
			},
			control:    slackDelivery(slackClock.Now(), slackEvent("Ev_control", "hello world")),
			frozen:     slackDelivery(slackClock.Now(), slackEvent("Ev_frozen", "hello world")),
			frozenOpts: []webhook.HandlerOption{webhook.WithSlackAnswerBudget(25 * time.Millisecond)},
		},
		{
			name: "a GitHub issue_comment", delivery: "a GitHub issue_comment", client: connectWebhookBus(t, frozen.server.URL(), ackClock),
			handler: func(pub webhook.Publisher, _ ...webhook.HandlerOption) http.Handler {
				return webhook.GitHubHandler(webhookSecret, "@legion", "", pub, noCI{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
			},
			control:       githubDelivery("issue_comment", "delivery-comment-control", comment("101")),
			frozen:        githubDelivery("issue_comment", "delivery-comment-frozen", comment("102")),
			cancelRequest: true,
		},
	}
	for _, route := range routes {
		control := startWebhookDelivery(route.handler(route.client), route.control.WithContext(t.Context()))
		wantDeliveryServed(t, route.delivery, testwait.Receive(t, route.delivery+" control to be served", control))
	}

	frozen.freeze(t)
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pub := observedWebhookPublish{route.client, make(chan context.Context, 1), make(chan error, 1)}
			sentBefore := route.client.Conn.Stats().OutMsgs
			answered := startWebhookDelivery(route.handler(pub, route.frozenOpts...), route.frozen.WithContext(ctx))

			publishCtx := testwait.Receive(t, route.delivery+" to reach the frozen publisher", pub.started)
			wantErr := context.DeadlineExceeded
			if !route.cancelRequest {
				if _, ok := publishCtx.Deadline(); !ok {
					t.Fatal("Slack publish context has no answer-budget deadline")
				}
			} else {
				testwait.Until(t, route.delivery+" to send its publish on the frozen connection", func() (uint64, bool) {
					sent := sentOnFrozenConnection(t, route.delivery+" to send its publish on the frozen connection", route.client)
					if sent > sentBefore {
						return sent, true
					}
					select {
					case answer := <-answered:
						t.Fatalf("%s answered %d %q before the row cancelled it, with %d messages sent on the frozen connection", route.delivery, answer.Code, answer.Body.String(), sent)
					case err := <-pub.result:
						t.Fatalf("%s publish ended before the row cancelled it, with %d messages sent on the frozen connection: %v", route.delivery, sent, err)
					default:
					}
					return sent, false
				})
				cancel()
				wantErr = context.Canceled
				if err := publishCtx.Err(); err != wantErr {
					t.Fatalf("%s publish context after caller cancellation = %v, want %v", route.delivery, err, wantErr)
				}
			}
			err := testwait.Receive(t, route.delivery+" publish to end", pub.result)
			if !errors.Is(err, wantErr) || (errors.Is(err, bus.ErrReconnecting) && !route.client.Conn.IsConnected()) {
				t.Fatalf("%s publish error = %v, want %v on the frozen connection", route.delivery, err, wantErr)
			}
			wantDeliveryFailed(t, route.delivery, testwait.Receive(t, route.delivery+" to answer 503", answered), publishFailureCode(err))
		})
	}
}

func TestSlackAnswerClockExpiresWithoutMovingItsSignatureClock(t *testing.T) {
	t.Parallel()
	signatureClock := clocktest.New(time.Unix(1_700_000_000, 0))
	answerTime := time.Unix(1_800_000_000, 0)
	answerClock := clocktest.New(answerTime)
	ackClock := clocktest.New(time.Unix(0, 0))
	frozen := newFrozenWebhookBus(t, bus.WithPublishAcknowledgementClock(ackClock))
	pub := observedWebhookPublish{frozen.client, make(chan context.Context, 1), make(chan error, 1)}
	handler := webhook.SlackHandler(webhookSecret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithSlackClock(signatureClock), webhook.WithSlackAnswerClock(answerClock))

	frozen.freeze(t)
	sentBefore := frozen.client.Conn.Stats().OutMsgs
	answered := startWebhookDelivery(handler, slackDelivery(signatureClock.Now(),
		slackEvent("Ev_answer_clock", "hello world")).WithContext(t.Context()))
	publishCtx := testwait.Receive(t, "the signed Slack delivery to reach the frozen publisher", pub.started)
	deadline := answerTime.Add(webhook.SlackAnswerBudget)
	answerClock.AwaitArmedAt(t, "the Slack answer budget", deadline)
	testwait.Until(t, "the Slack delivery to send its publish on the frozen connection", func() (uint64, bool) {
		sent := sentOnFrozenConnection(t, "the Slack delivery to send its publish on the frozen connection", frozen.client)
		return sent, sent > sentBefore
	})

	answerClock.Advance(webhook.SlackAnswerBudget - time.Nanosecond)
	if err := publishCtx.Err(); err != nil {
		t.Fatalf("Slack publish context immediately before the answer deadline = %v, want nil", err)
	}
	answerClock.Advance(time.Nanosecond)
	if err := publishCtx.Err(); err != context.DeadlineExceeded {
		t.Fatalf("Slack publish context at the answer deadline = %v, want context.DeadlineExceeded", err)
	}
	err := testwait.Receive(t, "the Slack publish to end at the answer deadline", pub.result)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Slack publish error = %v, want context.DeadlineExceeded", err)
	}
	wantDeliveryFailed(t, "the Slack delivery", testwait.Receive(t, "the Slack delivery to answer 503", answered), publishFailureCode(err))
}
