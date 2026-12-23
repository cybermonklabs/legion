package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// causePath is the path a registration takes.
type causePath int

const (
	causeFull causePath = iota + 1
	causeUnchanged
)

// causeWant is what a row requires of one registration: its path, its status, and for a refusal
// the reason the full path's consumer call answers, which is the second oracle where that call
// sends nothing.
type causeWant struct {
	path   causePath
	status int
	reason string
}

var (
	wantFullPath      = causeWant{path: causeFull, status: http.StatusOK}
	wantUnchangedPath = causeWant{path: causeUnchanged, status: http.StatusOK}
)

// causeBody is a registration's body, keyed by the JSON paths subscribeFieldClasses names.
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

// with is b with the field at path, a top-level field or one of delivery's, set to value.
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

// causeSession is a session a row registers: its id, the name of its consumer, the body its
// heartbeats send and the broker caller they present, none for nil.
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

// causeHook is a hook of a rig's session delivery that a row sets and clears while the rig runs:
// the delivery's own hook field is set once, before any goroutine reads it, to call this one.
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

// causeHooks are the hooks of a rig's session delivery the rows reach (sessionDelivery's fields
// of the same names).
type causeHooks struct {
	afterStoredRowRead, afterFilterUpdate, beforeRepairPlan, afterRepairPlan causeHook
	beforeConsumerDelete, beforeDeleteRepair, afterDeleteRepairFence         causeHook
	beforeNextPull                                                           causeHook
}

// causeRigConfig is what a row asks of a rig beyond the relay rig's own.
type causeRigConfig struct {
	clientOptions  []bus.ConnectOption
	storeOptions   []store.OpenOption
	sessionOptions []session.SessionRegistryOption
	knownOptions   []session.KnownSessionsOption
	// clientURL is where the rig's main client connects, a proxy of the server where a row takes
	// that connection off NATS alone; empty is the server itself. The session-consumer connection
	// and the test's view of the consumers stay on the server.
	clientURL string
	// interestURL is where a connection of the interest registry's own goes, a proxy of the server
	// where a row freezes the registry's reads apart from the main client; empty keeps the
	// registry on the main client's connection.
	interestURL string
	// deliveryURL is where the rig's session-consumer connection goes, a relay of the server where
	// a row drops one of its consumer calls (testnats.StartUnansweredRelayOn); empty is the server
	// itself.
	deliveryURL string
	// relayClock controls receipt and retry deadlines without shortening production durations.
	relayClock *clocktest.Fake
	// grantNow replaces the clock of the delivery's no-grant backoff where set.
	grantNow func() time.Time
	// debugLogs keeps the lines of the rig's routes and session delivery from Debug up in the
	// harness's log (debugLoggerTo), where the harness keeps them from Info: a registration on the
	// unchanged path writes its own lines at Debug (registrationLogLevel).
	debugLogs bool
}

// debugLoggerTo is the logger logging.NewWithWriter builds for machineID over w, keeping lines from
// Debug up rather than from Info. The logging package builds no logger below Info, so this sets the
// slog logger through the wrapper's unexported field, before any goroutine holds the wrapper.
func debugLoggerTo(machineID string, w io.Writer) *logging.Logger {
	logger := logging.NewWithWriter(machineID, w)
	field := reflect.ValueOf(logger).Elem().FieldByName("logger")
	debug := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(debug))
	return logger
}

// causeRig is one listener of a row: a relay rig whose routes read its own known-session store and
// count on its own productionCheckCounters, read through met.
type causeRig struct {
	*relayRig
	met   *metrics.Registry
	known *session.KnownSessions
	hooks *causeHooks
}

// newCauseRig builds a listener on the server at url; one that owns holds its machine's durable
// binding and relays the sessions it registers.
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
	if cfg.debugLogs {
		harness.config.logger = debugLoggerTo("test", harness.logs)
	}
	deliveryURL := url
	if cfg.deliveryURL != "" {
		deliveryURL = cfg.deliveryURL
	}
	consumers := newSessionConsumerRigOnHarness(t, harness, url, deliveryURL, nil, nil)
	met := metrics.New()
	counters := newProductionCheckCounters(met)
	consumers.deps.checkCounters = counters
	consumers.deps.consumers.checkCounters = counters
	// The rows assert which path each registration takes, not how soon, so the routes' bounds -
	// the known-session write's 1 s among them (knownRecordWriteBound) - are held until the test's
	// give-up, while Now reads the wall clock: a race build on a loaded runner once stretched a
	// first registration's known write past 1 s, which is the machine's verdict, not the row's.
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

// send serves one request on the rig's routes, presenting caller where it is not nil.
func (r *causeRig) send(method, path, body string, caller *ciphertoken.Caller) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if caller != nil {
		request = request.WithContext(withBrokerCaller(request.Context(), *caller))
	}
	recorder := httptest.NewRecorder()
	r.mux.ServeHTTP(recorder, request)
	return recorder
}

// postOK posts body to path and fails the row unless the rig answers 200.
func (r *causeRig) postOK(t *testing.T, path, body string) {
	t.Helper()
	if recorder := r.send(http.MethodPost, path, body, nil); recorder.Code != http.StatusOK {
		t.Fatalf("POST %s %s: %d %s", path, body, recorder.Code, recorder.Body.String())
	}
}

// registrations reads the rig's registration counter by path.
func (r *causeRig) registrations(t *testing.T) (full, unchanged int64) {
	t.Helper()
	return registrationsOn(t, r.met)
}

// registrationsOn reads envoy_listener_registrations_total by path on met, a listener's own
// productionCheckCounters' registry.
func registrationsOn(t *testing.T, met *metrics.Registry) (full, unchanged int64) {
	t.Helper()
	return termCounter(t, met, "envoy_listener_registrations_total", `{path="full"}`),
		termCounter(t, met, "envoy_listener_registrations_total", `{path="unchanged"}`)
}

// logCount counts the rig's log lines that carry line and name sessionID.
func (r *causeRig) logCount(line, sessionID string) int {
	count := 0
	for entry := range strings.Lines(r.harness.logs.String()) {
		if strings.Contains(entry, line) && strings.Contains(entry, sessionID) {
			count++
		}
	}
	return count
}

// causeCase is one row's run: a is the listener that answers the session's registrations and holds
// its machine's durable binding, and lastFrom the wire's log length when the last registration began.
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

// second builds rig B: a listener of the same server that does not hold the durable binding, whose
// session delivery holds the rewrites main gives every listener (wireSessionRewrites). A cause B
// meets for a session A answers reaches A through B's rewrite of the session's entry, which runs on
// goroutines of B's own, so a row awaits B's rewrites before A's next heartbeat. B's session bucket
// keeps the wrap a row asks for in cfg, which newRewriteRigWith's own wrap would replace.
func (c *causeCase) second(t *testing.T, cfg causeRigConfig) *causeRig {
	t.Helper()
	b := newCauseRig(t, c.url, false, cfg)
	wireSessionRewrites(t, b)
	return b
}

// register sends s's heartbeat to rig A and requires want of it.
func (c *causeCase) register(t *testing.T, s *causeSession, what string, want causeWant) subscribeAnswer {
	t.Helper()
	return c.registerBody(t, s, s.body, what, want)
}

// registerBody sends body as s's registration to rig A, reads the path it took by both oracles and
// requires want of it: the status, and the path by the counter and by the wire, or for a refusal by
// its reason.
func (c *causeCase) registerBody(t *testing.T, s *causeSession, body causeBody, what string, want causeWant) subscribeAnswer {
	t.Helper()
	encoded := s.encoded(t, body)
	rig := c.a
	answer, from := registerOnWire(t, c.wire, rig.sessionConsumerRig, rig.met, s, what, want, func() *httptest.ResponseRecorder {
		return rig.send(http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
	})
	c.lastFrom = from
	return answer
}

// registerOnWire runs send, one registration of s on rig, whose productionCheckCounters met reads,
// reads the path it took by both of registerBody's oracles on wire and requires want of it. Both
// ends of its window fence rig's actual producers. It answers the registration's answer and the
// wire's log length when the registration began. A listener whose requests go through more than
// its routes, an edge listener's credential among them, sends its own way.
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

// keep registers s in full, waits for its relay to pull from the consumer that registration
// created, and sends the heartbeat that must find it kept.
func (c *causeCase) keep(t *testing.T, s *causeSession) {
	t.Helper()
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat before the cause", wantUnchangedPath)
}

// fullThenUnchanged requires the registration after cause to take the full path and the one after
// it the unchanged path.
func (c *causeCase) fullThenUnchanged(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

// fullThenUnchangedAfterRestart is fullThenUnchanged for a cause that leaves the session with no
// consumer, so the full registration creates it again and that restarts A's relay, whose restart
// reads the consumer on a goroutine of its own (sessionRelays.restart). The heartbeat is sent only
// once the restart's pull, which follows that read, is on the wire, so the restart's read is not
// counted as the heartbeat's. The restarted relay's first pull is not one holdBetweenPulls holds.
func (c *causeCase) fullThenUnchangedAfterRestart(t *testing.T, s *causeSession, cause string) {
	t.Helper()
	c.register(t, s, "the registration after "+cause, wantFullPath)
	c.wire.awaitPull(t, s.consumer, c.lastFrom)
	c.register(t, s, "the heartbeat after the full registration that followed "+cause, wantUnchangedPath)
}

// holdBetweenPulls keeps A's relay from hearing B's consumer delete. The server ends the current
// pull at its normal expiry; the hook then holds the next request until the row ends, or until the
// row calls the release it answers. No message or reconnect is used to force the gap, since either
// could restart the consumer and mark A.
func (c *causeCase) holdBetweenPulls(t *testing.T, s *causeSession) (release func()) {
	t.Helper()
	reached, held := make(chan struct{}), make(chan struct{})
	var hold, released sync.Once
	// The hook runs on the relay's goroutine, so it waits on the test's bound without a call that
	// ends the test there.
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

// awaitCachedRow waits until rig A's copy of s's interest row holds what holds checks.
func (c *causeCase) awaitCachedRow(t *testing.T, s *causeSession, what string, holds func(topics []string) bool) {
	t.Helper()
	testwait.Eventually(t, "the answering listener's copy of the interest row of "+s.id+" to show "+what, func() bool {
		row, ok := c.a.harness.registry.Cached(s.id)
		return ok && holds(row.Topics)
	})
}

// awaitLog waits until rig's log holds more than before lines carrying line for s.
func awaitCauseLog(t *testing.T, rig *causeRig, s *causeSession, line string, before int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the listener's line %q for %s", line, s.id), func() bool {
		return rig.logCount(line, s.id) > before
	})
}

// requireCauseLogged fails the row unless rig wrote line for s since it held before such lines:
// the line of a plant that runs inside the request that made it.
func requireCauseLogged(t *testing.T, rig *causeRig, s *causeSession, line string, before int) {
	t.Helper()
	if rig.logCount(line, s.id) <= before {
		t.Fatalf("the plant did not take: the listener wrote no line %q for %s", line, s.id)
	}
}

// js is a JetStream context of the row's own on the server, which plays the server's own acts and
// an earlier build's writes. The wire follows its connection so a planting read of the stream
// cannot arrive inside a later heartbeat's no-stream-read window.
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
