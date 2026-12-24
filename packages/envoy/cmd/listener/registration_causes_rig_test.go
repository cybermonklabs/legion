package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	beforeNextPull                                                           causeHook
}

type causeRigConfig struct {
	clientOptions  []bus.ConnectOption
	storeOptions   []store.OpenOption
	sessionOptions []session.SessionRegistryOption
	knownOptions   []session.KnownSessionsOption
	clientURL      string
	interestURL    string
	deliveryURL    string
	relayClock     *clocktest.Fake
	grantNow       func() time.Time
}

type causeRig struct {
	*relayRig
	met   *metrics.Registry
	known *session.KnownSessions
	hooks *causeHooks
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
	consumers := newSessionConsumerRigOnHarness(t, harness, url, deliveryURL, nil, nil)
	met := metrics.New()
	counters := newProductionCheckCounters(met)
	consumers.deps.checkCounters = counters
	consumers.deps.consumers.checkCounters = counters
	consumers.deps.clock = heldBoundsToTheGiveUp(t)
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
	if cfg.relayClock != nil {
		relay.relays.clock = cfg.relayClock
	}
	if owns {
		relay.relays.setOwned(true)
	}
	return &causeRig{relayRig: relay, met: met, known: known, hooks: hooks}
}

func (r *causeRig) send(method, path, body string, caller *ciphertoken.Caller) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if caller != nil {
		request = request.WithContext(withBrokerCaller(request.Context(), *caller))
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
