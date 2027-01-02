//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type causePath int

const (
	causeFull causePath = iota + 1
	causeUnchanged
)

type causeWant struct {
	path   causePath
	status int
	reason string
}

var (
	wantFullPath      = causeWant{path: causeFull, status: http.StatusOK}
	wantUnchangedPath = causeWant{path: causeUnchanged, status: http.StatusOK}
)

type causeBody map[string]any

func (b causeBody) clone() causeBody {
	out := make(causeBody, len(b))
	for key, value := range b {
		switch v := value.(type) {
		case map[string]any:
			out[key] = map[string]any(causeBody(v).clone())
		case []string:
			out[key] = slices.Clone(v)
		default:
			out[key] = v
		}
	}
	return out
}

func (b causeBody) with(path string, value any) causeBody {
	out := b.clone()
	if parent, field, nested := strings.Cut(path, "."); nested {
		inner, _ := out[parent].(map[string]any)
		if inner == nil {
			inner = map[string]any{}
		}
		inner[field] = value
		out[parent] = inner
		return out
	}
	out[path] = value
	return out
}

type causeSession struct {
	id, consumer string
	body         causeBody
	caller       *ciphertoken.Caller
}

func newCauseSession(t *testing.T, name string, topics ...string) *causeSession {
	t.Helper()
	sessionID := "ses_cause_" + name + "_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session id %s names no consumer", sessionID)
	}
	return &causeSession{id: sessionID, consumer: consumer, body: causeBody{
		"session_id":      sessionID,
		"self_subscribed": true,
		"title":           "a session whose causes are planted",
		"dir":             "/work/causes",
		"topics":          slices.Clone(topics),
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-1"},
	}}
}

func (s *causeSession) encoded(t *testing.T, body causeBody) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", s.id, err)
	}
	return string(encoded)
}

type causeHook struct {
	fn atomic.Pointer[func(sessionID string)]
}

func (h *causeHook) set(fn func(sessionID string)) {
	if fn == nil {
		h.fn.Store(nil)
		return
	}
	h.fn.Store(&fn)
}

func (h *causeHook) call(sessionID string) {
	if fn := h.fn.Load(); fn != nil {
		(*fn)(sessionID)
	}
}

type causeHooks struct {
	afterStoredRowRead, afterFilterUpdate, beforeRepairPlan, afterRepairPlan causeHook
	beforeConsumerDelete, beforeDeleteRepair, afterDeleteRepairFence         causeHook
	beforeNextPull, beforeRelayPass, afterRunDropped                         causeHook
}

type causeRigConfig struct {
	clientOptions   []bus.ConnectOption
	storeOptions    []store.OpenOption
	sessionOptions  []session.SessionRegistryOption
	knownOptions    []session.KnownSessionsOption
	clientURL       string
	interestURL     string
	deliveryURL     string
	deliveryOptions []bus.ConnectOption
	relayClock      *clocktest.Fake
	grantNow        func() time.Time
}

const causePullExpires = time.Hour

func shortenCausePull(payload []byte) ([]byte, error) {
	var request map[string]json.RawMessage
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, err
	}
	if string(request["expires"]) != strconv.FormatInt(int64(causePullExpires), 10) || string(request["idle_heartbeat"]) != "15000000000" {
		return nil, fmt.Errorf("a cause rig's pull expiry and heartbeat = %s and %s, want %s and 15 s", request["expires"], request["idle_heartbeat"], causePullExpires)
	}
	request["expires"] = json.RawMessage("2000000000")
	request["idle_heartbeat"] = json.RawMessage("500000000")
	return json.Marshal(request)
}

type causeRig struct {
	*relayRig
	met   *metrics.Registry
	known *session.KnownSessions
	hooks *causeHooks
}

type causeRouteClock struct {
	*heldBounds
}

type causeDeadlineObservationKey struct{}

type causeDeadlineObservation struct {
	mu          sync.Mutex
	request     context.Context
	initial     time.Time
	initialSeen bool
	confirms    []time.Time
}

func (c *causeRouteClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if observation, ok := ctx.Value(causeDeadlineObservationKey{}).(*causeDeadlineObservation); ok {
		observation.mu.Lock()
		switch {
		case ctx == observation.request:
			if !observation.initialSeen {
				observation.initial = at
				observation.initialSeen = true
			}
		case ctx.Done() == nil && bus.LockHeld(ctx):
			observation.confirms = append(observation.confirms, at)
		}
		observation.mu.Unlock()
	}
	return c.heldBounds.WithDeadline(ctx, at)
}

func (o *causeDeadlineObservation) require(t *testing.T, sessionID, what string, want causeWant, ends time.Time, budget time.Duration) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.initialSeen {
		if want.path == causeFull || want.path == causeUnchanged {
			t.Errorf("%s recorded no initial registration deadline (session %s)", what, sessionID)
		}
	} else if !o.initial.Equal(ends) {
		t.Errorf("%s armed its initial registration deadline at %s, want the registration's end at %s: the route clock's moment plus the %s registration budget (session %s)",
			what, o.initial.Format(time.RFC3339Nano), ends.Format(time.RFC3339Nano), budget, sessionID)
	}
	if want.path == causeFull && want.status == http.StatusOK && len(o.confirms) != 1 {
		t.Errorf("%s recorded %d consumer confirm deadlines, want exactly one for a full-path consumer registration (session %s)",
			what, len(o.confirms), sessionID)
	}
	for _, asked := range o.confirms {
		if !asked.Equal(ends) {
			t.Errorf("%s armed its consumer confirm's deadline at %s, want the registration's end at %s: the route clock's moment plus the %s registration budget (session %s)",
				what, asked.Format(time.RFC3339Nano), ends.Format(time.RFC3339Nano), budget, sessionID)
		}
	}
}

func newCauseRig(t *testing.T, url string, owns bool, cfg causeRigConfig) *causeRig {
	t.Helper()
	clientURL := url
	if cfg.clientURL != "" {
		clientURL = cfg.clientURL
	}
	client := relayRigClient(t, clientURL, cfg.clientOptions...)
	interests := client.Conn
	if cfg.interestURL != "" {
		interests = testnats.Connect(t, cfg.interestURL)
	}
	harness := newListenerDeliveryHarnessOver(t, client, interests, nil, cfg.storeOptions, cfg.sessionOptions...)
	deliveryURL := url
	if cfg.deliveryURL != "" {
		deliveryURL = cfg.deliveryURL
	}
	consumers := newSessionConsumerRigOnHarness(t, harness, url, deliveryURL, nil, append([]bus.ConnectOption{bus.WithPullExpires(causePullExpires)}, cfg.deliveryOptions...))
	met := metrics.New()
	counters := newProductionCheckCounters(met)
	consumers.deps.checkCounters = counters
	consumers.deps.consumers.checkCounters = counters
	consumers.deps.clock = &causeRouteClock{heldBounds: &heldBounds{Fake: heldToTheGiveUpOn(t, clocktest.New(time.Now()))}}
	if cfg.grantNow != nil {
		consumers.deps.consumers.now = cfg.grantNow
	}
	hooks := &causeHooks{}
	delivery := consumers.deps.consumers
	delivery.afterStoredRowRead = func() { hooks.afterStoredRowRead.call("") }
	delivery.afterFilterUpdate = func() { hooks.afterFilterUpdate.call("") }
	delivery.beforeRepairPlan = func() { hooks.beforeRepairPlan.call("") }
	delivery.afterRepairPlan = func() { hooks.afterRepairPlan.call("") }
	delivery.beforeConsumerDelete = hooks.beforeConsumerDelete.call
	delivery.beforeDeleteRepair = hooks.beforeDeleteRepair.call
	delivery.afterDeleteRepairFence = hooks.afterDeleteRepairFence.call
	delivery.consumers.SetBeforeNextPull(hooks.beforeNextPull.call)
	known := openKnownSessionsOn(t, client.Conn, time.Now, cfg.knownOptions...)
	consumers.deps.known = known
	relay := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	relay.relays.beforeOwnershipDrain = func() { hooks.beforeRelayPass.call("") }
	relay.relays.beforeGapSettle = func(sessionID string, _ relayCancelReason, _ uint64) { hooks.afterRunDropped.call(sessionID) }
	if cfg.relayClock != nil {
		relay.relays.clock = cfg.relayClock
	}
	if owns {
		relay.relays.setOwned(endlessTerm())
	}
	return &causeRig{relayRig: relay, met: met, known: known, hooks: hooks}
}

func (r *causeRig) send(method, path, body string, caller *ciphertoken.Caller) *httptest.ResponseRecorder {
	return r.sendWithContext(context.Background(), method, path, body, caller)
}

func (r *causeRig) sendWithContext(ctx context.Context, method, path, body string, caller *ciphertoken.Caller) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if caller != nil {
		request = request.WithContext(withBrokerCaller(request.Context(), *caller))
	}
	if observation, ok := request.Context().Value(causeDeadlineObservationKey{}).(*causeDeadlineObservation); ok {
		observation.request = request.Context()
	}
	recorder := httptest.NewRecorder()
	r.mux.ServeHTTP(recorder, request)
	return recorder
}

func (r *causeRig) postOK(t *testing.T, path, body string) {
	t.Helper()
	if recorder := r.send(http.MethodPost, path, body, nil); recorder.Code != http.StatusOK {
		t.Fatalf("POST %s %s: %d %s", path, body, recorder.Code, recorder.Body.String())
	}
}

func (r *causeRig) registrations(t *testing.T) (full, unchanged int64) {
	t.Helper()
	return registrationsOn(t, r.met)
}

func registrationsOn(t *testing.T, met *metrics.Registry) (full, unchanged int64) {
	t.Helper()
	return termCounter(t, met, "envoy_listener_registrations_total", `{path="full"}`),
		termCounter(t, met, "envoy_listener_registrations_total", `{path="unchanged"}`)
}

func (r *causeRig) logCount(line, sessionID string) int {
	count := 0
	for entry := range strings.Lines(r.harness.logs.String()) {
		if strings.Contains(entry, line) && strings.Contains(entry, sessionID) {
			count++
		}
	}
	return count
}

type causeCase struct {
	url      string
	a        *causeRig
	wire     *causeWire
	lastFrom int
	heldPull func()
	heldLoop func()
}

func newCauseCase(t *testing.T, cfg causeRigConfig) *causeCase {
	t.Helper()
	return newCauseCaseOn(t, testnats.URL(t), cfg)
}

func newCauseCaseOn(t *testing.T, url string, cfg causeRigConfig, wireSubjects ...string) *causeCase {
	t.Helper()
	c := &causeCase{url: url, a: newCauseRig(t, url, true, cfg)}
	c.wire = watchCauseWire(t, url, wireSubjects...)
	return c
}

func (c *causeCase) second(t *testing.T, cfg causeRigConfig) *causeRig {
	t.Helper()
	b := newCauseRig(t, c.url, false, cfg)
	wireSessionRewrites(t, b)
	return b
}

func (c *causeCase) trustClock() *clocktest.Fake {
	moment := clocktest.New(time.Now())
	delivery := c.a.deps.consumers
	delivery.clock = clocktest.WithNow(delivery.clock, moment.Now)
	return moment
}

func (c *causeCase) handOver(t *testing.T, s *causeSession, next *causeRig) {
	t.Helper()
	testwait.Returns(t, "the first listener's session relays to stop", func() { c.a.relays.stop(testwait.Context(t)) })
	from := c.wire.syncRig(t, c.a.sessionConsumerRig)
	next.relays.setOwned(endlessTerm())
	c.wire.awaitPull(t, s.consumer, from)
	c.a = next
}

func (c *causeCase) register(t *testing.T, s *causeSession, what string, want causeWant) subscribeAnswer {
	t.Helper()
	return c.registerBody(t, s, s.body, what, want)
}

func (c *causeCase) registerBody(t *testing.T, s *causeSession, body causeBody, what string, want causeWant) subscribeAnswer {
	t.Helper()
	encoded := s.encoded(t, body)
	rig := c.a
	answer, from := registerOnWire(t, c.wire, rig.sessionConsumerRig, rig.met, s, what, want, func() *httptest.ResponseRecorder {
		route, recorded := rig.deps.clock.(*causeRouteClock)
		if !recorded {
			return rig.send(http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
		}
		observation := &causeDeadlineObservation{}
		ctx := context.WithValue(context.Background(), causeDeadlineObservationKey{}, observation)
		budget := rig.deps.registrationBudgetOr()
		ends := route.Now().Add(budget)
		recorder := rig.sendWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
		observation.require(t, s.id, what, want, ends, budget)
		return recorder
	})
	c.lastFrom = from
	return answer
}

func registerOnWire(t *testing.T, wire *causeWire, rig *sessionConsumerRig, met *metrics.Registry, s *causeSession, what string, want causeWant, send func() *httptest.ResponseRecorder) (subscribeAnswer, int) {
	t.Helper()
	from := wire.syncRig(t, rig)
	fullBefore, unchangedBefore := registrationsOn(t, met)
	recorder := send()
	fullAfter, unchangedAfter := registrationsOn(t, met)
	infos := wire.count(causeInfoSubject(s.consumer), from, wire.syncRig(t, rig))
	full, unchanged := fullAfter-fullBefore, unchangedAfter-unchangedBefore
	t.Logf("%s (%s): answered %d; envoy_listener_registrations_total full +%d, unchanged +%d; %d CONSUMER.INFO of its consumer",
		what, s.id, recorder.Code, full, unchanged, infos)
	if recorder.Code != want.status {
		t.Fatalf("%s of %s was answered %d %s, want %d", what, s.id, recorder.Code, recorder.Body.String(), want.status)
	}
	var answer subscribeAnswer
	var refusal struct {
		Reason string `json:"reason"`
	}
	if recorder.Code == http.StatusOK {
		answer.raw = recorder.Body.String()
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
		}
	} else if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal of %s: %v: %s", what, err, recorder.Body.String())
	}
	switch want.path {
	case causeFull:
		independent := infos > 0
		second := fmt.Sprintf("the wire carried %d CONSUMER.INFO of %s (want at least one)", infos, s.consumer)
		if want.reason != "" {
			independent = refusal.Reason == want.reason
			second = fmt.Sprintf("the refusal's reason is %q (want %q, which only the full path's consumer call answers)", refusal.Reason, want.reason)
		}
		if full != 1 || !independent {
			t.Errorf("%s did not take the full path by both oracles: envoy_listener_registrations_total moved full by %d and unchanged by %d (want full by 1), and %s",
				what, full, unchanged, second)
		}
	case causeUnchanged:
		if full != 0 || unchanged != 1 || infos != 0 {
			t.Errorf("%s did not take the unchanged path by both oracles: envoy_listener_registrations_total moved unchanged by %d and full by %d (want unchanged by 1 and full by 0), and the wire carried %d CONSUMER.INFO of %s (want none)",
				what, unchanged, full, infos, s.consumer)
		}
	}
	return answer, from
}

func (c *causeCase) keep(t *testing.T, s *causeSession) {
	t.Helper()
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat before the cause", wantUnchangedPath)
}

func (c *causeCase) fullThenUnchanged(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

func (c *causeCase) fullThenUnchangedOnANewRun(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	first, before := c.a.heldRunOf(s.id), c.a.deps.consumers.marks.Load()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	testwait.Until(t, "a new run of the relay of "+s.id+" to restart its consumer for the epoch that the registration after "+cause+" recorded", func() (uint64, bool) {
		run := c.a.heldRunOf(s.id)
		if run == nil || run == first {
			return 0, false
		}
		at := run.restartedAt.Load()
		return at, at > before
	})
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

func (r *relayRig) heldRunOf(sessionID string) *relayRun {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.records {
		if record.sessionID == sessionID && !record.ending && record.owner != nil {
			return record.owner
		}
	}
	return nil
}

func (c *causeCase) fullThenUnchangedAfterRestart(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.resumeRelayLoop()
	c.wire.awaitPull(t, s.consumer, c.lastFrom)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

func (c *causeCase) holdRelayLoop(t *testing.T) {
	t.Helper()
	reached, held, bound := make(chan struct{}, 1), make(chan struct{}), testwait.Context(t)
	c.a.hooks.beforeRelayPass.set(func(string) {
		select {
		case reached <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-bound.Done():
		}
	})
	c.heldLoop = sync.OnceFunc(func() {
		c.a.hooks.beforeRelayPass.set(nil)
		close(held)
	})
	t.Cleanup(c.heldLoop)
	c.a.relays.enqueue("ses_cause_loop_wake_"+id.New(), relayCheck, 0, relayConsumerFloor{})
	testwait.Receive(t, "A's relay loop to hold before its next pass", reached)
}

func (c *causeCase) resumeRelayLoop() {
	if c.heldLoop != nil {
		c.heldLoop()
	}
}

func (c *causeCase) holdBetweenPulls(t *testing.T, s *causeSession) (release func()) {
	t.Helper()
	reached, held := make(chan struct{}), make(chan struct{})
	var hold, released sync.Once
	bound := testwait.Context(t)
	c.a.hooks.beforeNextPull.set(func(sessionID string) {
		if sessionID == s.id {
			hold.Do(func() {
				close(reached)
				select {
				case <-held:
				case <-bound.Done():
				}
			})
		}
	})
	release = func() { released.Do(func() { close(held) }) }
	c.heldPull = release
	t.Cleanup(func() {
		c.a.hooks.beforeNextPull.set(nil)
		release()
	})
	testwait.Receive(t, "the relay to finish its outstanding pull and hold its next request", reached)
	testwait.Eventually(t, "no pull request to wait on the session's consumer", func() bool {
		info, err := c.a.consumers.Info(testwait.Context(t), s.id)
		return err == nil && info.NumWaiting == 0
	})
	return release
}

type heldPullCase struct {
	*causeCase
	pulls *testnats.UnansweredRelay
	held  atomic.Bool
}

func newHeldPullCase(t *testing.T, s *causeSession, wireSubjects ...string) *heldPullCase {
	t.Helper()
	c, url := &heldPullCase{}, testnats.URL(t)
	c.pulls = testnats.StartPublishRewriteRelayOn(t, url, causePullSubject(s.consumer), func(payload []byte) ([]byte, error) {
		if c.held.Load() {
			return payload, nil
		}
		return shortenCausePull(payload)
	})
	c.causeCase = newCauseCaseOn(t, url, causeRigConfig{deliveryURL: c.pulls.URL()}, wireSubjects...)
	return c
}

func (c *heldPullCase) holdBetweenPulls(t *testing.T, s *causeSession) {
	t.Helper()
	c.causeCase.holdBetweenPulls(t, s)
	c.held.Store(true)
}

func (c *causeCase) awaitCachedRow(t *testing.T, s *causeSession, what string, holds func(topics []string) bool) {
	t.Helper()
	testwait.Eventually(t, "the answering listener's copy of the interest row of "+s.id+" to show "+what, func() bool {
		row, ok := c.a.harness.registry.Cached(s.id)
		return ok && holds(row.Topics)
	})
}

func awaitCauseLog(t *testing.T, rig *causeRig, s *causeSession, line string, before int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the listener's line %q for %s", line, s.id), func() bool {
		return rig.logCount(line, s.id) > before
	})
}

func requireCauseLogged(t *testing.T, rig *causeRig, s *causeSession, line string, before int) {
	t.Helper()
	if rig.logCount(line, s.id) <= before {
		t.Fatalf("the plant did not take: the listener wrote no line %q for %s", line, s.id)
	}
}

func (c *causeCase) js(t *testing.T) natsgo.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, c.url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	c.wire.follows = append(c.wire.follows, causeWireConn{"the test's JetStream connection " + id.New(), conn.PublishMsg})
	return js
}
