package main

// The rows of TestEveryCauseOfAFullRegistrationTakesTheFullPath: each cause of a full registration
// (registrationCauses) planted where it arises, on the listener that answers the session and holds
// its machine's durable binding, and, for a cause another listener can meet, on a second listener
// of the same server.

import (
	"encoding/json"
	"errors"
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
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEveryCauseOfAFullRegistrationTakesTheFullPath runs one row for each member of
// registrationCauses, named by the cause, and fails for a member with no planting row in causeRows
// and for a row whose cause the list no longer holds. Each row registers a session in full on a
// listener that holds its machine's durable binding (rig A), sends an unchanged heartbeat so the
// session is kept, plants its cause where it arises, and then requires the next registration to
// take the full path and the one after it the unchanged path. A cause another listener can meet
// is planted there too, on a second listener of the same server (rig B), which does not hold the
// binding, while rig A answers the session's heartbeats.
//
// Two oracles read each registration's path, and they must agree: the delta of
// envoy_listener_registrations_total{path="full"} and {path="unchanged"} on rig A's own
// productionCheckCounters, and the wire, where an account-wide $JS.API.> subscription counts the
// CONSUMER.INFO requests of the session's consumer the registration sent, which the full path's
// consumer call makes and an unchanged heartbeat never does. A registration the full path refuses
// before its consumer call reads nothing, so there the second oracle is the refusal itself, whose
// reason only the full path's consumer call answers. Before each heartbeat that must take the
// unchanged path, a row waits for any relay restart the step before it started, so no restart's
// consumer read is counted as the heartbeat's.
func TestEveryCauseOfAFullRegistrationTakesTheFullPath(t *testing.T) {
	t.Parallel()
	listed := make(map[registrationCause]bool, len(registrationCauses))
	for _, entry := range registrationCauses {
		listed[entry.cause] = true
		row, ok := causeRows[entry.cause]
		if !ok {
			t.Errorf("registrationCauses member %d (%s) has no planting row in causeRows", entry.cause, entry.what)
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.plant(t)
		})
	}
	for cause, row := range causeRows {
		if !listed[cause] {
			t.Errorf("planting row %s plants cause %d, which registrationCauses does not list", row.name, cause)
		}
	}
}

// causeRow is the planting row of one cause: its name and what it runs.
type causeRow struct {
	name  string
	plant func(t *testing.T)
}

// causeRows is the planting row of each member of registrationCauses.
var causeRows = map[registrationCause]causeRow{
	causeFieldChanged:              {"FieldChanged", plantFieldChanged},
	causePrincipalChanged:          {"PrincipalChanged", plantPrincipalChanged},
	causeAdmissionMoved:            {"AdmissionMoved", plantAdmissionMoved},
	causeNothingKept:               {"NothingKept", plantNothingKept},
	causeEntryWrittenByAnother:     {"EntryWrittenByAnother", plantEntryWrittenByAnother},
	causeInterestRowMoved:          {"InterestRowMoved", plantInterestRowMoved},
	causeKnownRecordNotStored:      {"KnownRecordNotStored", plantKnownRecordNotStored},
	causePlanDiffers:               {"PlanDiffers", plantPlanDiffers},
	causeReturnFromUnresponsive:    {"ReturnFromUnresponsive", plantReturnFromUnresponsive},
	causeGrantRefused:              {"GrantRefused", plantGrantRefused},
	causeWarningsDiffer:            {"WarningsDiffer", plantWarningsDiffer},
	causeFilterUnconfirmed:         {"FilterUnconfirmed", plantFilterUnconfirmed},
	causeConsumerMissing:           {"ConsumerMissing", plantConsumerMissing},
	causeConsumerMissingOffRelay:   {"ConsumerMissingOffRelay", plantConsumerMissingOffRelay},
	causeConsumerRecreated:         {"ConsumerRecreated", plantConsumerRecreated},
	causeConsumerDeletedAndCreated: {"ConsumerDeletedAndCreated", plantConsumerDeletedAndCreated},
	causeConsumerUnconfirmed:       {"ConsumerUnconfirmed", plantConsumerUnconfirmed},
	causeDeleteRepairUnanswered:    {"DeleteRepairUnanswered", plantDeleteRepairUnanswered},
	causeDeleteRepairReadFailed:    {"DeleteRepairReadFailed", plantDeleteRepairReadFailed},
	causeFormerHolderUnnarrowed:    {"FormerHolderUnnarrowed", plantFormerHolderUnnarrowed},
	causeLeftOutTopic:              {"LeftOutTopic", plantLeftOutTopic},
}

// The lines a planting waits for, or reads to know its plant took, each written with the session's id.
const (
	causeRelayPausedNoConsumer = "session relay paused: the session has no consumer; its next registration creates one"
	causeFilterUnjudged        = "session consumer filter written and left unjudged"
	causeFormerUnnarrowed      = "listener role takeover left the former holder's consumer filter unnarrowed"
	causeRecordStands          = "listener known-session record not written; the record that stands names this registration's principal"
	causeRepairReadFailed      = "listener could not read the record of a session whose consumer it is repairing"
)

// causeControllerRole is the Legion controller role the rows that move a controller lane claim; its
// notice lane is causeControllerLane.
const causeControllerRole = "legion-causes-controller"

var causeControllerLane = func() string {
	lane, ok := bus.ControllerNoticeLane(causeControllerRole)
	if !ok {
		panic(causeControllerRole + " names no controller notice lane")
	}
	return lane
}()

// errCausePlantedRead is what a planted bucket read fails with.
var errCausePlantedRead = errors.New("a bucket read the row planted to fail")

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
	harness := newListenerDeliveryHarnessOver(t, client, interests, cfg.storeOptions, cfg.sessionOptions...)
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

// causeWire reads, off the wire, the JetStream API requests sent in a row's account, as
// watchTakeoverWire does: a connection of the row's own subscribes every API subject, and sync
// reads the channel up to a mark. The server hands on what one connection sends in the order that
// connection sent it, and sets no order between two connections: it can answer a request, and the
// registration that sent it can return, before it hands the wire that request's copy. So a mark
// the wire's own connection publishes after a registration's answer orders only what that
// connection sent. A count that must hold every request another connection sent before the mark
// needs a mark on that connection too, supplied for that observation or kept in follows. log holds
// each subject read so far, in order, and data each one's body, at the same index.
type causeWire struct {
	conn     *natsgo.Conn
	messages chan *natsgo.Msg
	mark     string
	follows  []causeWireConn
	log      []string
	data     [][]byte
}

// causeWireConn is a connection a causeWire follows: name says which, and publish sends a mark on
// it, as takeoverWire.countAfter's publishMark does.
type causeWireConn struct {
	name    string
	publish func(mark *natsgo.Msg) error
}

// causeWireOwnMark names the mark the wire's own connection publishes.
const causeWireOwnMark = "the wire's own connection"

// subjects defaults to all JetStream API requests. A row that needs a real no-responders answer
// observes only the subjects it counts: subscribing to an absent consumer's pull subject would
// itself supply interest and suppress that answer.
func watchCauseWire(t *testing.T, url string, subjects ...string) *causeWire {
	t.Helper()
	w := &causeWire{conn: testnats.Connect(t, url), messages: make(chan *natsgo.Msg, 1<<16), mark: "causewire.mark." + id.New()}
	if len(subjects) == 0 {
		subjects = []string{"$JS.API.>"}
	}
	for _, subject := range append(slices.Clone(subjects), w.mark) {
		if _, err := w.conn.ChanSubscribe(subject, w.messages); err != nil {
			t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
		}
	}
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the wire reading's subscriptions: %v", err)
	}
	return w
}

// sync reads what the wire carried up to a mark published now on its own connection, on each
// connection it follows, and on the producers of this observation. Each mark carries the name of
// the connection that published it and reaches the channel after every message that connection
// sent before it. Producers supplied for one observation are not followed by later observations.
func (w *causeWire) sync(t *testing.T, producers ...causeWireConn) int {
	t.Helper()
	if err := w.conn.PublishMsg(&natsgo.Msg{Subject: w.mark, Data: []byte(causeWireOwnMark)}); err != nil {
		t.Fatalf("publish the wire mark: %v", err)
	}
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the wire mark: %v", err)
	}
	pending := make([]string, 1, 1+len(w.follows)+len(producers))
	pending[0] = causeWireOwnMark
	for _, scope := range [2][]causeWireConn{w.follows, producers} {
		for _, follow := range scope {
			if err := follow.publish(&natsgo.Msg{Subject: w.mark, Data: []byte(follow.name)}); err != nil {
				t.Fatalf("publish the wire mark on %s: %v", follow.name, err)
			}
			pending = append(pending, follow.name)
		}
	}
	awaited := func() string {
		return "the wire marks of " + strings.Join(pending, " and ") + ", each published after the requests of its connection the count is of"
	}
	what := awaited()
	for len(pending) > 0 {
		msg := testwait.Receive(t, what, w.messages)
		if msg.Subject != w.mark {
			w.log, w.data = append(w.log, msg.Subject), append(w.data, msg.Data)
			continue
		}
		if index := slices.Index(pending, string(msg.Data)); index >= 0 {
			pending = slices.Delete(pending, index, index+1)
			what = awaited()
		}
	}
	return len(w.log)
}

// syncRig fences the stores, listener consumer calls and test consumer reads of the rig being
// measured now. It selects that rig on each call, including after a case replaces its listener.
// Core marks pass a selective relay without releasing or waiting for an intercepted API request.
func (w *causeWire) syncRig(t *testing.T, rig *sessionConsumerRig) int {
	t.Helper()
	ctx := testwait.Context(t)
	return w.sync(t,
		causeWireConn{"the listener's main connection", func(mark *natsgo.Msg) error { return rig.harness.client.Connection().PublishMsg(mark) }},
		causeWireConn{"the listener's session-consumer connection", func(mark *natsgo.Msg) error { return rig.deps.consumers.consumers.Publish(ctx, mark) }},
		causeWireConn{"the test's view of the session consumers", func(mark *natsgo.Msg) error { return rig.consumers.Publish(ctx, mark) }},
	)
}

// syncConsumer fences a secondary listener's completed consumer work while its connection is
// usable. Later heartbeats must not follow a listener the row has stopped or frozen.
func (w *causeWire) syncConsumer(t *testing.T, consumers *bus.SessionConsumers) {
	t.Helper()
	ctx := testwait.Context(t)
	w.sync(t, causeWireConn{"the secondary listener's session-consumer connection", func(mark *natsgo.Msg) error { return consumers.Publish(ctx, mark) }})
}

// count counts subject in the log between from and to.
func (w *causeWire) count(subject string, from, to int) int {
	count := 0
	for _, seen := range w.log[from:to] {
		if seen == subject {
			count++
		}
	}
	return count
}

// awaitPull waits until the log holds a pull request of consumer past from: a relay that restarted
// sends one once its restart has read and settled the consumer (sessionRelays.restart), and the
// pull a relay already runs sends its next only when its request expires, 30 s on.
func (w *causeWire) awaitPull(t *testing.T, consumer string, from int) {
	t.Helper()
	subject := causePullSubject(consumer)
	if slices.Contains(w.log[from:], subject) {
		return
	}
	for {
		msg := testwait.Receive(t, "a pull request of "+consumer+" from the relay's restart", w.messages)
		if msg.Subject == w.mark {
			continue
		}
		w.log, w.data = append(w.log, msg.Subject), append(w.data, msg.Data)
		if msg.Subject == subject {
			return
		}
	}
}

func causeInfoSubject(consumer string) string {
	return "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer
}

func causePullSubject(consumer string) string {
	return "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + consumer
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

// causeReadFault is a bucket handle whose next read of one key fails with the error armed for it;
// every other call is the embedded handle's.
type causeReadFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeReadFault) wrap(kv natsgo.KeyValue) natsgo.KeyValue { f.KeyValue = kv; return f }

func (f *causeReadFault) arm(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.key, f.err = key, err
}

func (f *causeReadFault) takenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taken
}

func (f *causeReadFault) Get(key string) (natsgo.KeyValueEntry, error) {
	f.mu.Lock()
	if f.err != nil && key == f.key {
		err := f.err
		f.err = nil
		f.taken++
		f.mu.Unlock()
		return nil, err
	}
	f.mu.Unlock()
	return f.KeyValue.Get(key)
}

// causeWriteFault is a bucket handle whose next write of one key - a put, a create or an update at
// a revision - fails with the error armed for it, sending nothing; every other call is the
// embedded handle's.
type causeWriteFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeWriteFault) wrap(kv natsgo.KeyValue) natsgo.KeyValue { f.KeyValue = kv; return f }

func (f *causeWriteFault) arm(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.key, f.err = key, err
}

func (f *causeWriteFault) takenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taken
}

func (f *causeWriteFault) refusal(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil || key != f.key {
		return nil
	}
	err := f.err
	f.err = nil
	f.taken++
	return err
}

func (f *causeWriteFault) Put(key string, value []byte) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Put(key, value)
}

func (f *causeWriteFault) Create(key string, value []byte) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Create(key, value)
}

func (f *causeWriteFault) Update(key string, value []byte, revision uint64) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Update(key, value, revision)
}

// A field of class "full-path cause" changed, each alone, and plugin and plugin_version changed
// while delivery.consumer is false: a change to a version that still reads an unasked relay frame
// is answered 200, and a change to a plugin that reads none is refused 409, as the full path
// answers it, after which nothing is kept.
func plantFieldChanged(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "fields", "notifications.team.causes")
	s.body = s.body.with("plugin", consumerPluginPackage).with("plugin_version", consumerPluginMinimumVersion)
	c.keep(t, s)

	changes := map[string]any{
		"capabilities":       []string{"causes-capability"},
		"client_instance_id": "causes-instance-2",
		"delivery.consumer":  false,
		"delivery.epoch":     "epoch-2",
		"dir":                "/work/causes-elsewhere",
		"title":              "a session whose title changed",
		"topics":             []string{"notifications.team.causes", "notifications.team.causes-more"},
	}
	var fields, whileConsumer []string
	for field, class := range subscribeFieldClasses {
		switch class {
		case fieldFullPathCause:
			fields = append(fields, field)
		case fieldRidesEntryWriteWhileConsumer:
			whileConsumer = append(whileConsumer, field)
		}
	}
	slices.Sort(fields)
	slices.Sort(whileConsumer)
	// delivery.consumer goes last: it leaves the session on the consumer a plugin that reads an
	// unasked relay frame is given, which the plugin rows after it need.
	if slices.Contains(fields, "delivery.consumer") {
		fields = append(slices.DeleteFunc(fields, func(field string) bool { return field == "delivery.consumer" }), "delivery.consumer")
	}
	for _, field := range fields {
		value, ok := changes[field]
		if !ok {
			t.Errorf("subscribe field %s is a full-path cause, and the planting row changes it nowhere", field)
			continue
		}
		if field == "delivery.consumer" {
			// A client that asks for no consumer sends no epoch either, so the relay restarts.
			s.body = s.body.with("delivery", map[string]any{"consumer": value})
		} else {
			s.body = s.body.with(field, value)
		}
		c.register(t, s, "a registration whose "+field+" changed", wantFullPath)
		if field == "delivery.epoch" || field == "delivery.consumer" {
			// A new epoch restarts the session's relay, whose restart reads the consumer.
			c.wire.awaitPull(t, s.consumer, c.lastFrom)
		}
		c.register(t, s, "the heartbeat after "+field+" changed", wantUnchangedPath)
	}

	pluginChanges := map[string]struct {
		value   string
		refused bool
	}{
		"plugin":         {value: "@example/causes-plugin", refused: true},
		"plugin_version": {value: "99.0.0"},
	}
	for _, field := range whileConsumer {
		change, ok := pluginChanges[field]
		if !ok {
			t.Errorf("subscribe field %s is a full-path cause while delivery.consumer is false, and the planting row changes it nowhere", field)
			continue
		}
		changed := s.body.with(field, change.value)
		if !change.refused {
			s.body = changed
			c.register(t, s, "a registration whose "+field+" changed while delivery.consumer is false", wantFullPath)
			c.register(t, s, "the heartbeat after "+field+" changed", wantUnchangedPath)
			continue
		}
		c.registerBody(t, s, changed, "a registration whose "+field+" changed while delivery.consumer is false, to a plugin that reads no relay frame it did not ask for",
			causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested})
		c.fullThenUnchanged(t, s, "the refusal of a changed "+field+", which kept nothing")
	}

	c.registerBody(t, s, s.body.with("plugin_version", "13.0.0"),
		"a registration whose plugin_version changed while delivery.consumer is false, to a build that reads no unasked relay frame",
		causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested})
	c.fullThenUnchanged(t, s, "the refusal of a plugin_version below the unasked-relay minimum")
}

// The principal changed, and then the token's projects with the principal kept.
func plantPrincipalChanged(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "principal", "notifications.team.causes")
	caller := ciphertoken.Caller{Session: s.id, Person: "causes@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"CAUSES"}}
	s.caller = &caller
	c.keep(t, s)

	other := caller
	other.Person = "causes-other@example.com"
	s.caller = &other
	c.fullThenUnchanged(t, s, "a change of the principal")

	wider := other
	wider.Projects = []string{"CAUSES", "CAUSESB"}
	if wider.Principal() != other.Principal() {
		t.Fatalf("the projects' change changed the principal from %q to %q; the row needs it kept", other.Principal(), wider.Principal())
	}
	s.caller = &wider
	c.fullThenUnchanged(t, s, "a change of the token's projects")
}

// requireCausePrincipalCleared fails the row unless the known-session record of s names no
// principal recorded, as another principal's admission leaves it.
func requireCausePrincipalCleared(t *testing.T, known *session.KnownSessions, s *causeSession) {
	t.Helper()
	record, found, err := known.Read(testwait.Context(t), s.id)
	if err != nil || !found || record.PrincipalRecorded {
		t.Fatalf("the plant did not take: the known-session record of %s is %+v (found %t, %v); want one naming no principal recorded", s.id, record, found, err)
	}
}

// Another principal's admission clears the principal from the session's known-session record: on
// the answering listener's known store, and on a second listener, whose registration as that
// principal it refuses after the admission.
func plantAdmissionMoved(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "admission", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)

	if _, err := c.a.known.AdmitRegistration(ctx, s.id, "service:causes-other", nil, nil); err != nil {
		t.Fatalf("admit another principal's registration of %s: %v", s.id, err)
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "another principal's admission on this listener")

	b := c.second(t, causeRigConfig{})
	refused := s.body.with("delivery", map[string]any{"consumer": false})
	other := ciphertoken.Caller{Session: s.id, Service: "causes-other"}
	if recorder := b.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, refused), &other); recorder.Code != http.StatusConflict {
		t.Fatalf("the second listener answered another principal's registration %d %s; want it admitted and then refused 409", recorder.Code, recorder.Body.String())
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "another principal's admission on a second listener")
}

// Nothing kept: a registration the listener refuses, after which the kept body runs the full path,
// and a restart of the listener, whose next task holds the binding with nothing kept.
func plantNothingKept(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "nothing", "notifications.team.causes")
	c.keep(t, s)

	refused := s.body.with("delivery", map[string]any{"consumer": false})
	c.registerBody(t, s, refused, "a registration the listener refuses, from a client that asks for no consumer and reads no relay frame it did not ask for",
		causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested})
	c.fullThenUnchanged(t, s, "a refused registration, which kept nothing")

	from := c.wire.syncRig(t, c.a.sessionConsumerRig)
	next := newCauseRig(t, c.url, false, causeRigConfig{})
	c.a.relays.setOwned(false)
	c.wire.syncRig(t, c.a.sessionConsumerRig)
	next.relays.setOwned(true)
	c.wire.awaitPull(t, s.consumer, from)
	c.a = next
	c.fullThenUnchanged(t, s, "a restart of the listener")
}

// The entry written by another writer: an edge renewal through the answering listener's registry,
// and a repository gap mark a second listener sets.
func plantEntryWrittenByAnother(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "entry", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)

	if err := c.a.harness.sessions.RenewWithin(ctx, s.id, func(session.SessionEntry) bool { return true }, nil); err != nil {
		t.Fatalf("renew the entry of %s: %v", s.id, err)
	}
	c.fullThenUnchanged(t, s, "an edge renewal of the entry on this listener")

	b := c.second(t, causeRigConfig{})
	if err := b.harness.sessions.SetRepositoryGap(ctx, s.id, id.New(), nil); err != nil {
		t.Fatalf("mark the repository gap of %s: %v", s.id, err)
	}
	c.fullThenUnchanged(t, s, "a repository gap mark a second listener set on the entry")
}

// The interest row moved: an unsubscribe on the answering listener, and one on a second listener.
func plantInterestRowMoved(t *testing.T) {
	const second = "notifications.team.causes-second"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "row", "notifications.team.causes", second)
	c.keep(t, s)
	unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, second)
	without := func(topics []string) bool { return !slices.Contains(topics, second) }

	c.a.postOK(t, "/v1/interests/unsubscribe", unsubscribe)
	c.awaitCachedRow(t, s, "the unsubscribe", without)
	c.fullThenUnchanged(t, s, "an unsubscribe on this listener")

	b := c.second(t, causeRigConfig{})
	b.postOK(t, "/v1/interests/unsubscribe", unsubscribe)
	c.awaitCachedRow(t, s, "the unsubscribe", without)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "an unsubscribe on a second listener")
}

// The known record not stored: a full registration whose record write the bucket refused while the
// record that stands names the registration's principal (200, nothing kept), and a record an
// earlier build wrote on a second listener's connection with no principal recorded.
func plantKnownRecordNotStored(t *testing.T) {
	refusal := &causeWriteFault{}
	c := newCauseCase(t, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(refusal.wrap)}})
	s := newCauseSession(t, "known", "notifications.team.causes")
	c.keep(t, s)

	refusal.arm(s.id, fmt.Errorf("the known-session bucket took no write: %w", bus.ErrRefused))
	stands := c.a.logCount(causeRecordStands, s.id)
	s.body = s.body.with("title", "a session whose known-session record the bucket refused")
	c.register(t, s, "a registration whose known-session record write the bucket refused", wantFullPath)
	if refusal.takenCount() == 0 {
		t.Fatalf("the plant did not take: the registration wrote no known-session record of %s", s.id)
	}
	requireCauseLogged(t, c.a, s, causeRecordStands, stands)
	c.fullThenUnchanged(t, s, "a registration whose known-session record was not stored")

	b := c.second(t, causeRigConfig{})
	earlier, err := json.Marshal(map[string]any{
		"session_id": s.id,
		"title":      "a session an earlier build recorded",
		"topics":     []string{"notifications.team.causes"},
		"last_seen":  time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	kv, err := b.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := kv.Put(s.id, earlier); err != nil {
		t.Fatalf("write an earlier build's known-session record of %s: %v", s.id, err)
	}
	requireCausePrincipalCleared(t, c.a.known, s)
	c.fullThenUnchanged(t, s, "a known-session record an earlier build left with no principal recorded")
}

// causeClaim claims role for s on rig.
func causeClaim(t *testing.T, rig *causeRig, s *causeSession, role string) {
	t.Helper()
	rig.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, s.id, role))
}

// requireCauseLaneDropped fails the row unless answer names the controller lane as a private
// subject s may not register: the plan it was answered from left the lane out.
func requireCauseLaneDropped(t *testing.T, answer subscribeAnswer, s *causeSession) {
	t.Helper()
	if !slices.ContainsFunc(answer.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, causeControllerLane+" was not registered")
	}) {
		t.Fatalf("the plant did not take: the full registration of %s kept its controller lane %s (warnings %v)", s.id, causeControllerLane, answer.Warnings)
	}
}

// The plan from the cache differs: the session follows its project's controller lane while it
// holds the controller role, and the role claim reaper's delete of the claim, made here as a
// delete of the claim's key, on the answering listener's connection and on a second listener's,
// leaves the lane out of the plan.
func plantPlanDiffers(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "plan", "notifications.team.causes", causeControllerLane)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	freeClaim := func(rig *causeRig) {
		t.Helper()
		kv, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role claim bucket: %v", err)
		}
		if err := kv.Delete(store.RoleClaimKeyOf(causeControllerRole)); err != nil {
			t.Fatalf("delete the claim of %s: %v", causeControllerRole, err)
		}
	}

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of its project's controller role")
	freeClaim(c.a)
	requireCauseLaneDropped(t, c.register(t, s, "the registration after the controller claim was freed on this listener's connection", wantFullPath), s)
	c.register(t, s, "the heartbeat after the full registration that followed the freed claim", wantUnchangedPath)

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of the controller role again")
	b := c.second(t, causeRigConfig{})
	freeClaim(b)
	requireCauseLaneDropped(t, c.register(t, s, "the registration after the controller claim was freed on a second listener's connection", wantFullPath), s)
	c.register(t, s, "the heartbeat after the full registration that followed the freed claim", wantUnchangedPath)
}

// A return from unresponsive: the session's last registration ages past the live window.
func plantReturnFromUnresponsive(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "unresponsive", "notifications.team.causes")
	c.keep(t, s)
	live, _ := c.a.harness.sessions.Windows()
	c.a.harness.sessionClock.Advance(live + time.Millisecond)
	if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Unresponsive {
		t.Fatalf("the plant did not take: %s reads %s past the live window, want %s", s.id, state, session.Unresponsive)
	}
	c.fullThenUnchanged(t, s, "the session's return from unresponsive")
}

// The delivery grant refused: another session's consumer call is refused for want of the grant,
// which starts the listener's no-grant backoff, so the session's next heartbeat is refused
// no_grant by the full path; a refusal keeps nothing, so once the backoff has passed with the grant
// restored a second full registration comes before the unchanged one.
func plantGrantRefused(t *testing.T) {
	grant := clocktest.New(time.Now())
	c := newCauseCase(t, causeRigConfig{grantNow: grant.Now})
	s := newCauseSession(t, "grant", "notifications.team.causes")
	c.keep(t, s)

	other := newCauseSession(t, "grant-other", "notifications.team.causes")
	refused := fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, bus.ErrPublishDenied)
	consumers := c.a.deps.consumers.consumers
	consumers.SetInfoFault(func(consumer string) error {
		if consumer == other.consumer {
			return refused
		}
		return nil
	})
	recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", other.encoded(t, other.body), nil)
	consumers.SetInfoFault(nil)
	var refusal subscribeRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || recorder.Code != http.StatusServiceUnavailable || refusal.Reason != deliveryReasonNoGrant {
		t.Fatalf("the plant did not take: another session's registration whose consumer call the server refused for want of a grant was answered %d %s (%v); want 503 %s",
			recorder.Code, recorder.Body.String(), err, deliveryReasonNoGrant)
	}

	c.register(t, s, "the heartbeat while the listener's delivery grant is refused",
		causeWant{path: causeFull, status: http.StatusServiceUnavailable, reason: deliveryReasonNoGrant})
	grant.Advance(noGrantBackoff + time.Millisecond)
	c.fullThenUnchanged(t, s, "the grant restored once its refusal's backoff passed")
}

// requireCauseUncapturedWarning fails the row unless answer warns, or does not warn, that no
// stream subject captures topic.
func requireCauseUncapturedWarning(t *testing.T, answer subscribeAnswer, s *causeSession, topic string, warned bool) {
	t.Helper()
	if got := slices.Contains(answer.Warnings, listenerwire.UncapturedTopicWarning(topic, s.id)); got != warned {
		t.Fatalf("the answer to %s warns that no subject captures %s: %t, want %t (warnings %v)", s.id, topic, got, warned, answer.Warnings)
	}
}

// The warnings no longer match the held subjects, either way, on a listener whose client reads the
// deployed subjects again every 100 ms, with a subject this build does not compile
// (rollNewerSubject): a session registered while no subject captures rollTopic is warned, and a
// newer build's start then adds the subject; a session registered while the subject captures it
// is not warned, and an operator then retires the subject. A third session, following a role
// lane, a role lane's exception lane and a topic outside notifications., stays on the unchanged
// path across both changes.
func plantWarningsDiffer(t *testing.T) {
	url := testnats.URL(t)
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic only a newer build's subject captures", rollTopic)
	}
	deployNewerBuildsStream(t, url)
	c := newCauseCaseOn(t, url, causeRigConfig{clientOptions: []bus.ConnectOption{bus.WithStreamSubjectsRefresh(100 * time.Millisecond)}})
	js := c.js(t)
	client := c.a.harness.client
	roleLane := contracts.RoleTopicPrefix + "causes-role"
	control := newCauseSession(t, "warnings-control", roleLane, bus.ExceptionTopicPrefix+roleLane, "causes.outside")
	warned := newCauseSession(t, "warnings-warned", rollTopic)
	unwarned := newCauseSession(t, "warnings-unwarned", rollTopic)
	c.keep(t, control)

	awaitDeployedCapture(t, client, rollTopic, false)
	requireCauseUncapturedWarning(t, c.register(t, warned, "the first registration", wantFullPath), warned, rollTopic, true)
	awaitPulled(t, c.a.consumers, []string{warned.id})
	c.register(t, warned, "the heartbeat before the cause", wantUnchangedPath)
	addStreamSubject(t, js, rollNewerSubject)
	awaitDeployedCapture(t, client, rollTopic, true)
	requireCauseUncapturedWarning(t, c.register(t, warned, "the registration after a subject came to capture the topic its kept answer warned", wantFullPath), warned, rollTopic, false)
	c.register(t, warned, "the heartbeat after that full registration", wantUnchangedPath)
	c.register(t, control, "the heartbeat after the subject was added", wantUnchangedPath)

	requireCauseUncapturedWarning(t, c.register(t, unwarned, "the first registration", wantFullPath), unwarned, rollTopic, false)
	awaitPulled(t, c.a.consumers, []string{unwarned.id})
	c.register(t, unwarned, "the heartbeat before the cause", wantUnchangedPath)
	retireStreamSubject(t, js, rollNewerSubject)
	awaitDeployedCapture(t, client, rollTopic, false)
	requireCauseUncapturedWarning(t, c.register(t, unwarned, "the registration after the subject that captured its topic was retired", wantFullPath), unwarned, rollTopic, true)
	c.register(t, unwarned, "the heartbeat after that full registration", wantUnchangedPath)
	c.register(t, control, "the heartbeat after the subject was retired", wantUnchangedPath)
}

// A filter write whose fence ends unconfirmed: the relay's settle after the restart a new epoch
// makes on the answering listener, whose read of the row after its write fails (left unjudged),
// and an unsubscribe's refollow on a second listener whose fence read fails the same way.
func plantFilterUnconfirmed(t *testing.T) {
	const second = "notifications.team.causes-second"
	interests := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)}})
	s := newCauseSession(t, "filter", "notifications.team.causes", second)
	c.keep(t, s)

	var plant atomic.Bool
	c.a.hooks.afterStoredRowRead.set(func(string) {
		// The relay restart's own read of the row is this one; the fence's read after its write
		// is the next read of the key.
		if plant.CompareAndSwap(true, false) {
			interests.arm(s.id, errCausePlantedRead)
		}
	})
	unjudged := c.a.logCount(causeFilterUnjudged, s.id)
	plant.Store(true)
	s.body = s.body.with("delivery.epoch", "epoch-2")
	c.register(t, s, "a registration of a new epoch, which restarts the relay", wantFullPath)
	restarted := c.lastFrom
	awaitCauseLog(t, c.a, s, causeFilterUnjudged, unjudged)
	c.a.hooks.afterStoredRowRead.set(nil)
	c.wire.awaitPull(t, s.consumer, restarted)
	c.fullThenUnchanged(t, s, "the relay settle's filter write left unjudged on this listener")

	secondInterests := &causeReadFault{}
	b := c.second(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(secondInterests.wrap)}})
	var armed atomic.Bool
	b.hooks.afterFilterUpdate.set(func(string) {
		if armed.CompareAndSwap(false, true) {
			secondInterests.arm(s.id, errCausePlantedRead)
		}
	})
	unjudged = b.logCount(causeFilterUnjudged, s.id)
	if err := c.a.consumers.UpdateFilter(testwait.Context(t), s.id, []string{contracts.LegacyAgentSubject(s.id)}); err != nil {
		t.Fatalf("set the consumer's filter before B's refollow: %v", err)
	}
	if err := b.deps.consumers.refollow(testwait.Context(t), b.deps, s.id); err != nil {
		t.Fatalf("refollow the stored row on the second listener: %v", err)
	}
	b.hooks.afterFilterUpdate.set(nil)
	requireCauseLogged(t, b, s, causeFilterUnjudged, unjudged)
	// B's unjudged write reaches A through B's rewrite of the entry, made off this goroutine.
	b.deps.consumers.rewrites.await(testwait.Context(t))
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "an unsubscribe's filter write left unjudged on a second listener")
}

// The consumer missing at the relay: the server removes the session's consumer, as its inactive
// threshold does, and the relay pauses with no consumer.
func plantConsumerMissing(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "missing", "notifications.team.causes")
	c.keep(t, s)
	paused := c.a.logCount(causeRelayPausedNoConsumer, s.id)
	if err := c.js(t).DeleteConsumer(bus.Stream, s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", s.id, err)
	}
	awaitCauseLog(t, c.a, s, causeRelayPausedNoConsumer, paused)
	c.register(t, s, "the registration after the relay paused with no consumer", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// The lines A's relay writes when it hears a delete of its session's consumer: the pull that waited
// on the consumer ends, and the restart that follows pauses where the consumer is gone
// (sessionRelays.restartFailed).
const (
	causeRelayPullEnded = "session relay pull ended; restarting at the ack floor"
	causeRelayPaused    = "session relay paused: the session has no consumer; its next registration creates one"
)

// reapOnSecond plays rig B's session reaper on s: B deletes s's entry and then its consumer, and a
// registration of s on rig A lands between B's read of the deleted entry and B's delete of the
// consumer, so B's repair after the delete runs (deleteConsumer). arm sets the fault of B's repair
// once the delete is answered, and disarm clears it once the repair's fence has ended; either may
// be nil. It returns once the rewrites of the entry B's repair asked for have ended, since those
// are how B's delete and repair reach A, and once A's relay has heard the delete and ended the
// restart it makes for it. The registration in the race restarts A's relay, whose new pull waits
// on the consumer when B deletes it (holdBetweenPulls holds one request only), so A's relay hears
// the delete and pauses, or pulls again from the consumer B's repair made, at a moment nothing else
// orders: a pause that marked the session during the row's next full registration left that
// registration unkept, and a restart's consumer read could land in the next heartbeat's window.
func (c *causeCase) reapOnSecond(t *testing.T, b *causeRig, s *causeSession, arm, disarm func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := b.harness.sessions.Delete(ctx, s.id); err != nil {
		t.Fatalf("delete the entry of %s on the second listener: %v", s.id, err)
	}
	testwait.Eventually(t, "A's copy to observe the entry's deletion before the racing registration", func() bool {
		_, state := c.a.harness.sessions.Lookup(s.id)
		return state == session.Gone
	})
	var heard, paused, beforeDelete int
	b.hooks.beforeConsumerDelete.set(func(sessionID string) {
		if sessionID == s.id {
			c.register(t, s, "the registration that lands between the second listener's read of the deleted entry and its delete of the consumer", wantFullPath)
			awaitPulled(t, c.a.consumers, []string{s.id})
			c.register(t, s, "the heartbeat kept before the second listener deletes the consumer", wantUnchangedPath)
			heard, paused = c.a.logCount(causeRelayPullEnded, s.id), c.a.logCount(causeRelayPaused, s.id)
			beforeDelete = c.wire.syncRig(t, c.a.sessionConsumerRig)
		}
	})
	b.hooks.beforeDeleteRepair.set(func(sessionID string) {
		if sessionID == s.id && arm != nil {
			arm()
		}
	})
	b.hooks.afterDeleteRepairFence.set(func(sessionID string) {
		if sessionID == s.id && disarm != nil {
			disarm()
		}
	})
	defer func() {
		b.hooks.beforeConsumerDelete.set(nil)
		b.hooks.beforeDeleteRepair.set(nil)
		b.hooks.afterDeleteRepairFence.set(nil)
	}()
	if !b.deps.consumers.deleteConsumer(ctx, b.deps, s.id, nil) {
		t.Fatalf("the second listener's delete of the consumer of %s did not reach its repair", s.id)
	}
	b.deps.consumers.rewrites.await(ctx)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	testwait.Eventually(t, "A's relay to hear the second listener's delete of the consumer", func() bool {
		return c.a.logCount(causeRelayPullEnded, s.id) > heard
	})
	pull := causePullSubject(s.consumer)
	testwait.Eventually(t, "A's relay to end its restart after the delete: paused, or pulling from the consumer B's repair made", func() bool {
		if c.a.logCount(causeRelayPaused, s.id) > paused {
			return true
		}
		return slices.Contains(c.wire.log[beforeDelete:c.wire.syncRig(t, c.a.sessionConsumerRig)], pull)
	})
}

// The consumer missing, met outside the relay: a second listener's repair after its delete whose
// Ensure the server answers with an error, so the consumer stays deleted.
func plantConsumerMissingOffRelay(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "missing-off-relay", "notifications.team.causes")
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	consumers := b.deps.consumers.consumers
	var faulted atomic.Int32
	c.reapOnSecond(t, b, s, func() {
		consumers.SetInfoFault(func(consumer string) error {
			if consumer != s.consumer {
				return nil
			}
			faulted.Add(1)
			return &jetstream.APIError{Code: http.StatusInternalServerError, Description: "a consumer read the row planted the server to refuse"}
		})
	}, func() { consumers.SetInfoFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair made no consumer call for %s", s.id)
	}
	c.fullThenUnchangedAfterRestart(t, s, "a second listener's repair whose Ensure the server refused")
}

// The consumer created again at a new start: the relay's restart at the ack floor, which a pause on
// an unanswered frame after an answered one makes, creates the consumer again at the unanswered
// frame's sequence; and a second listener's registration of the session whose repair creates the
// consumer again after a delete raced it.
func plantConsumerRecreated(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	c := newCauseCase(t, causeRigConfig{relayClock: relayClock})
	s := newCauseSession(t, "recreated", "notifications.team.causes")
	c.keep(t, s)
	ctx := testwait.Context(t)
	unanswered := c.recreateAtFloor(t, s, relayClock)
	awaitPulled(t, c.a.consumers, []string{s.id})
	answer := c.register(t, s, "the registration after the relay's restart created the consumer again at a new start", wantFullPath)
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != unanswered {
		t.Errorf("the full registration after the restart answered %s, want consumer_start %d", answer.raw, unanswered)
	}
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)

	b := c.second(t, causeRigConfig{})
	js := c.js(t)
	var deleted atomic.Bool
	b.hooks.afterRepairPlan.set(func(string) {
		if deleted.CompareAndSwap(false, true) {
			if err := js.DeleteConsumer(bus.Stream, s.consumer); err != nil {
				t.Errorf("delete the consumer of %s under the second listener's repair: %v", s.id, err)
			}
		}
	})
	b.postOK(t, "/v1/interests/subscribe", s.encoded(t, s.body))
	b.hooks.afterRepairPlan.set(nil)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	if !deleted.Load() {
		t.Fatalf("the plant did not take: the second listener's registration of %s made no repair", s.id)
	}
	if _, err := c.a.consumers.Info(ctx, s.id); err != nil {
		t.Fatalf("the plant did not take: the second listener's repair left %s no consumer: %v", s.id, err)
	}
	c.register(t, s, "the registration after a second listener's repair created the consumer again", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// recreateAtFloor has the relay of s on rig A, whose relay clock is relayClock, create its consumer
// again at a new start, as its restart at the ack floor does after a pause on an unanswered frame
// that follows an answered one: a stand-in of the session answers one frame and leaves the next
// unanswered, the relay pauses once that frame's receipt wait passes and restarts once its first
// backoff does, and the restart creates the consumer at the unanswered frame's sequence. The
// stand-in then answers the frame the restart sends again, and the call returns once the consumer
// has acknowledged it, answering that sequence, the consumer's new start.
func (c *causeCase) recreateAtFloor(t *testing.T, s *causeSession, relayClock *clocktest.Fake) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	var answering atomic.Bool
	answering.Store(true)
	standIn := startSessionStandIn(t, c.url, s.id, func(frame relayedFrame) []string {
		if answering.Load() {
			return answerDone(frame)
		}
		return nil
	})
	acked := func(seq uint64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the consumer of %s to ack through %d", s.id, seq), func() (string, bool) {
			info, err := c.a.consumers.Info(ctx, s.id)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= seq
		})
	}
	agent := contracts.LegacyAgentSubject(s.id)
	_, first := c.a.storeEvent(t, agent)
	acked(first)
	standIn.receive(t, 1)
	answering.Store(false)
	_, unanswered := c.a.storeEvent(t, agent)
	standIn.receive(t, 1)
	relayClock.AwaitArmedAt(t, "the unanswered frame's receipt deadline", relayClock.Now().Add(relayReceiptWait))
	relayClock.Advance(relayReceiptWait)
	relayClock.AwaitArmedAt(t, "the paused relay's restart deadline", relayClock.Now().Add(relayPauseFirst))
	relayClock.Advance(relayPauseFirst)
	replayed := standIn.receive(t, 1)[0]
	testwait.Until(t, fmt.Sprintf("the relay's restart to create the consumer of %s again at %d", s.id, unanswered), func() (string, bool) {
		info, err := c.a.consumers.Info(ctx, s.id)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("start %d", info.Config.OptStartSeq), info.Config.OptStartSeq == unanswered
	})
	answering.Store(true)
	for _, reply := range answerDone(replayed) {
		standIn.reply(replayed, reply)
	}
	acked(unanswered)
	return unanswered
}

// The consumer deleted and created again by another listener: a second listener's session reaper
// deletes the consumer, and its repair creates it again for the registration that landed between.
func plantConsumerDeletedAndCreated(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "deleted-created", "notifications.team.causes")
	c.keep(t, s)
	standIn := startSessionStandIn(t, c.url, s.id, answerDone)
	before, err := c.a.consumers.Info(testwait.Context(t), s.id)
	if err != nil {
		t.Fatal(err)
	}
	_, acknowledged := c.a.storeEvent(t, contracts.LegacyAgentSubject(s.id))
	standIn.receive(t, 1)
	testwait.Eventually(t, "the consumer's ack floor to advance before B deletes it", func() bool {
		info, err := c.a.consumers.Info(testwait.Context(t), s.id)
		return err == nil && info.AckFloor.Stream >= acknowledged
	})
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	c.reapOnSecond(t, b, s, nil, nil)
	ctx := testwait.Context(t)
	info, err := c.a.consumers.Info(ctx, s.id)
	if err != nil {
		t.Fatalf("the plant did not take: the second listener's repair left %s no consumer: %v", s.id, err)
	}
	if info.Config.OptStartSeq <= before.Config.OptStartSeq {
		t.Fatalf("B recreated the consumer at %d, want a new start past %d", info.Config.OptStartSeq, before.Config.OptStartSeq)
	}
	answer := c.register(t, s, "the registration after a second listener deleted the consumer and created it again", wantFullPath)
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration after the repair answered %s, want the consumer's start %d", answer.raw, info.Config.OptStartSeq)
	}
	entry, err := c.a.harness.sessions.Get(s.id)
	if err != nil || entry.ConsumerStart != info.Config.OptStartSeq {
		t.Errorf("the full registration stored consumer_start %d, %v; want %d", entry.ConsumerStart, err, info.Config.OptStartSeq)
	}
	// A's relay ended its restart after the delete in one of two ways (reapOnSecond): it found the
	// consumer B's repair made and pulls from it, and this registration restarts nothing; or it
	// paused, and this registration, which names that consumer, restarts it onto it. The heartbeat
	// waits for a pull on that consumer, which in the second way follows the restart's consumer
	// read, so that read is not the heartbeat's; the first way leaves no new pull to wait for.
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// The consumer unconfirmed by the registration's own repair: a full registration whose repair's
// read of the session's record fails, on the answering listener, and the same registration on a
// second listener, whose entry write moves the revision the answering listener keeps.
func plantConsumerUnconfirmed(t *testing.T) {
	sessions := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(sessions.wrap)}})
	s := newCauseSession(t, "unconfirmed", "notifications.team.causes")
	c.keep(t, s)

	var plant atomic.Bool
	c.a.hooks.beforeRepairPlan.set(func(string) {
		if plant.CompareAndSwap(true, false) {
			sessions.arm(s.id, errCausePlantedRead)
		}
	})
	failed := c.a.logCount(causeRepairReadFailed, s.id)
	plant.Store(true)
	s.body = s.body.with("title", "a session whose repair could not read its record")
	c.register(t, s, "a registration whose repair could not read the session's record", wantFullPath)
	c.a.hooks.beforeRepairPlan.set(nil)
	if sessions.takenCount() == 0 {
		t.Fatalf("the plant did not take: the registration's repair read no record of %s", s.id)
	}
	requireCauseLogged(t, c.a, s, causeRepairReadFailed, failed)
	c.fullThenUnchanged(t, s, "a registration whose consumer its repair left unconfirmed")

	secondSessions := &causeReadFault{}
	b := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(secondSessions.wrap)}})
	var armed atomic.Bool
	b.hooks.beforeRepairPlan.set(func(string) {
		if armed.CompareAndSwap(false, true) {
			secondSessions.arm(s.id, errCausePlantedRead)
		}
	})
	failed = b.logCount(causeRepairReadFailed, s.id)
	b.postOK(t, "/v1/interests/subscribe", s.encoded(t, s.body))
	b.hooks.beforeRepairPlan.set(nil)
	requireCauseLogged(t, b, s, causeRepairReadFailed, failed)
	c.wire.syncConsumer(t, b.deps.consumers.consumers)
	c.fullThenUnchanged(t, s, "a second listener's registration whose consumer its repair left unconfirmed")
}

// A repair after a delete whose Ensure did not answer: a second listener's repair whose consumer
// create fails unsent, as one whose answer was lost, so it may have created the consumer; here it
// created none.
func plantDeleteRepairUnanswered(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "repair-unanswered", "notifications.team.causes")
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	b := c.second(t, causeRigConfig{})
	consumers := b.deps.consumers.consumers
	var faulted atomic.Int32
	c.reapOnSecond(t, b, s, func() {
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != s.consumer {
				return nil
			}
			faulted.Add(1)
			return natsgo.ErrTimeout
		})
	}, func() { consumers.SetCreateFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair sent no consumer create for %s", s.id)
	}
	c.fullThenUnchangedAfterRestart(t, s, "a second listener's repair whose consumer create did not answer")
}

// A repair after a delete whose read of its target fails, and one whose read finds no record, as a
// replica that lags answers while the leader holds the record, on a second listener.
func plantDeleteRepairReadFailed(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "repair-read", "notifications.team.causes")
	c.keep(t, s)
	c.holdBetweenPulls(t, s)
	sessions := &causeReadFault{}
	b := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(sessions.wrap)}})
	for _, plant := range []struct {
		err   error
		cause string
	}{
		{errCausePlantedRead, "a second listener's repair whose read of the session's record failed"},
		{natsgo.ErrKeyNotFound, "a second listener's repair whose read found no record of the session"},
	} {
		taken := sessions.takenCount()
		c.reapOnSecond(t, b, s, func() { sessions.arm(s.id, plant.err) }, func() { sessions.arm("", nil) })
		if sessions.takenCount() == taken {
			t.Fatalf("the plant did not take: the second listener's repair read no record of %s", s.id)
		}
		c.fullThenUnchangedAfterRestart(t, s, plant.cause)
	}
}

// A former holder's consumer filter left unnarrowed by a takeover: another session claims the
// controller role the session holds, on a second listener and then on the answering one, and the
// claimant listener's narrowing of the session's consumer ends with its fence read failing.
func plantFormerHolderUnnarrowed(t *testing.T) {
	interests := &causeReadFault{}
	c := newCauseCase(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)}})
	s := newCauseSession(t, "former", "notifications.team.causes", causeControllerLane)
	claimant := newCauseSession(t, "former-claimant", "notifications.team.causes-claimant")
	roleTopic := contracts.RoleTopicPrefix + causeControllerRole
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of its project's controller role")

	secondInterests := &causeReadFault{}
	b := c.second(t, causeRigConfig{storeOptions: []store.OpenOption{store.WithBucketWrap(secondInterests.wrap)}})
	b.postOK(t, "/v1/interests/subscribe", claimant.encoded(t, claimant.body))
	takeOver := func(rig *causeRig, fault *causeReadFault, where string) {
		t.Helper()
		var armed atomic.Bool
		rig.hooks.afterFilterUpdate.set(func(string) {
			if armed.CompareAndSwap(false, true) {
				fault.arm(s.id, errCausePlantedRead)
			}
		})
		unnarrowed := rig.logCount(causeFormerUnnarrowed, s.id)
		causeClaim(t, rig, claimant, causeControllerRole)
		rig.hooks.afterFilterUpdate.set(nil)
		requireCauseLogged(t, rig, s, causeFormerUnnarrowed, unnarrowed)
		// A narrowing left undone on a second listener reaches A through B's rewrite of the
		// entry too, made off this goroutine; the answering listener holds no rewrites.
		rig.deps.consumers.rewrites.await(testwait.Context(t))
		c.wire.syncConsumer(t, rig.deps.consumers.consumers)
		c.awaitCachedRow(t, s, "the takeover", func(topics []string) bool { return !slices.Contains(topics, roleTopic) })
		c.fullThenUnchanged(t, s, "a takeover of the session's controller role whose narrowing was left undone "+where)
	}
	takeOver(b, secondInterests, "on a second listener")

	causeClaim(t, c.a, s, causeControllerRole)
	c.fullThenUnchanged(t, s, "the session's claim of the controller role back")
	takeOver(c.a, interests, "on this listener")
}

// A left-out topic in the stored row: an earlier build's write of the row with a topic outside
// notifications., which the session's consumer filter leaves out, on the answering listener's
// connection and on a second listener's.
func plantLeftOutTopic(t *testing.T) {
	const leftOut = "causes.left-out"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "left-out", "notifications.team.causes")
	c.keep(t, s)
	plantRow := func(rig *causeRig, where string) {
		t.Helper()
		row, ok := c.a.harness.registry.Cached(s.id)
		if !ok {
			t.Fatalf("the answering listener's copy holds no interest row of %s", s.id)
		}
		row.Topics = append(slices.Clone(row.Topics), leftOut)
		value, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("open the interest bucket: %v", err)
		}
		if _, err := kv.Put(s.id, value); err != nil {
			t.Fatalf("write an earlier build's interest row of %s: %v", s.id, err)
		}
		c.awaitCachedRow(t, s, "the earlier build's row", func(topics []string) bool { return slices.Contains(topics, leftOut) })
		answer := c.register(t, s, "the registration after an earlier build stored a left-out topic in the row "+where, wantFullPath)
		if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.Contains(warning, leftOut) }) {
			t.Errorf("the full registration after the earlier build's row names no warning of %s (warnings %v)", leftOut, answer.Warnings)
		}
		c.register(t, s, "the heartbeat after the full registration that followed the left-out topic", wantUnchangedPath)
	}
	plantRow(c.a, "on this listener's connection")
	plantRow(c.second(t, causeRigConfig{}), "on a second listener's connection")
}
