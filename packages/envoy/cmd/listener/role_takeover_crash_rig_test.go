// The rig and observation helpers of TestATakeoverCopyThatStopsOrRunsAgainLosesNothing
// (role_takeover_crash_test.go): one listener over a stream of its own, and the reads a row makes
// of what it stored.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// crashTakeoverLane is the prefix of the listener's takeover records, written out: a row reads a
// record from the stream as the stream holds it, by its subject.
const crashTakeoverLane = "notifications.envoy.takeover."

// crashRig is one listener - its /v1 routes, its session relays, its role lane and the kept lane's
// sweep - over a stream of its own (testnats.URL hands each row an account of its own). The
// listener's clock (cfg.now) is a stateClock the row moves: a kept copy's age and a takeover
// record's life are measured by it. The configuration's own bounds (cfg.clock) hold on a clock
// nothing moves (holdDeliveryBounds; heldBounds' doc names the one kept-lane window that stays on
// the machine's clock), or on the row's own fake where the row gives one (crashDeliveryClock), so
// no pass, handover resolution or keep of the row ends on a bound a loaded machine outlasted,
// while its pauses run on the real clock. Both are set before the relays, the role forwarder and
// the role lane take their copies of the configuration. The routes' bounds
// (deps.clock) hold the same way, or run on the clock the row gave (crashRouteClock). The session
// relays' clock (sessionRelays.clock) is no part of the configuration: the rig sets it to a clock
// whose Now stands still (newRelayBounds) before the binding starts the first relay (setOwned), so
// no relay sends a frame again for a receipt wait a loaded machine outlasted. The listener's
// forwards (cfg.forwardRole) pass a hold a row can set (holdForward). The stream keeps its own
// clock, so the time it stored each of those forwards is read on the row's clock (storedAt). The
// session registry stands on the harness's still session clock (listenerDeliveryHarness.sessionClock),
// so a session the row registered stays live however long the row runs, whatever the row does to
// the listener's clock; every other listener a row starts over the rig's stream (anotherListener,
// depsOn) runs its session registry on that same clock. The listener's bus client waits for each
// request it needs answered until the test's give-up, with its own bounds held (heldClient).
//
// Its routes answer under two machine ids. mux is the listener's own: a session that registers
// through it is relayed here, to its stand-in. away is the routes of a machine whose listener is
// gone: a session that registers and claims through it has a consumer and a live record, and no
// listener relays it, so nothing reads its own subject but a takeover's pass. A row about a pass
// uses such a previous holder, so the copy it sees is the pass's and not the session relay's.
type crashRig struct {
	t *testing.T
	// ctx is the context of every bus call the rig makes, its relays' stop at the row's end among
	// them, of every bus call its rows make themselves, and of the sweeps they run: the test
	// binary's deadline less the shared wait's margin (testwait.Context), ended with the row. A
	// helper a row calls that takes t and no context (waitForKeptRoleMessage, awaitAcked) makes
	// its calls under a testwait.Context of its own, which ends at the same moment.
	ctx context.Context
	// url is the server as the user of the row's own connections: its sessions' stand-ins among
	// them (relayed).
	url       string
	clock     *stateClock
	harness   listenerDeliveryHarness
	deps      *listenerDeps
	mux       *http.ServeMux
	away      *http.ServeMux
	consumers *bus.SessionConsumers
	// lane is a session's own connection, which publishes on role lanes and stores raw messages.
	lane *natsgo.Conn
	hold atomic.Pointer[func(contracts.Envelope)]
	// storeOffsets is, for each forward of the listener's that the stream stored, by its stream
	// sequence, how far the row's clock ran ahead of the stream's when it did (recordStores).
	storeOffsets sync.Map
	// inFlight is each forward of the listener's whose acknowledgement the rig has not yet read and
	// recorded (recordStores): the channel closed once it has, and the subject it publishes on.
	inFlight struct {
		sync.Mutex
		forwards map[chan struct{}]string
	}
	// storeOrder, when set, holds a record of a forward's store time until a reader asked for it
	// (crashStoreOrder).
	storeOrder *storeOrder
	// afterStore, when set, is the answer a forward of the listener's gives once the stream
	// answered it, with the subject the forward was published on and that answer, in place of the
	// answer itself: a row holds or loses an acknowledgement of a forward the stream stored
	// (afterStoreOf, afterStoreOnOf).
	afterStore atomic.Pointer[func(string, contracts.Envelope, bus.StoredAck) (bus.StoredAck, error)]
	// releaseGates holds shared fixture gates each listener cleanup releases before joining
	// that listener's own admitted handovers.
	releaseGates []func()
	// roleLane is the listener's own role-lane client (bus.ConnectRoleLane), which a row drains to
	// leave the shared queue group to another listener's lane.
	roleLane *bus.Client
}

// crashRigSettings is what a row sets of the listener its crash rig builds (crashRigOption).
type crashRigSettings struct {
	keptScanMax   int
	routeClock    clock.Clock
	edge          *edgeGrant
	deliveryClock *clocktest.Fake
	storeOrder    *storeOrder
}

// crashRigOption is one setting of the listener a crash rig builds, applied to its configuration
// before the relays, the role forwarder and the role lane take their copies of it, and to its
// routes before they answer a request.
type crashRigOption func(*crashRigSettings)

// crashKeptScanMax sets how many messages one takeover pass and one kept-lane read take on the
// listener (listenerDeliveryHandlerConfig.keptScanMax), and on every other listener of the row
// (anotherListener), so a row about passes past that bound stores a few dozen messages rather
// than hundreds.
func crashKeptScanMax(n int) crashRigOption {
	return func(s *crashRigSettings) { s.keptScanMax = n }
}

// crashRouteClock puts the listener's /v1 routes on c (listenerDeps.clock): the budget a claim
// gives its store work (sendRequestBudget) and the reads under it, which a row then ends by
// moving c. A rig given none holds its routes' bounds on a clock nothing moves
// (holdRouteBounds), so no row is answered by a budget a loaded machine outlasted. Either way the
// bounds of the work a claim hands the listener's configuration - its takeover record's write,
// its passes and its handover - hold on the configuration's own clock (holdDeliveryBounds), which
// c does not move.
func crashRouteClock(c clock.Clock) crashRigOption {
	return func(s *crashRigSettings) { s.routeClock = c }
}

// crashDeliveryClock puts the listener's configuration's own bounds (cfg.clock) on a heldBounds
// over fake, a clocktest.New fake of the row's own, in place of one nothing moves
// (holdDeliveryBounds), and builds the role forward on it too: a row whose verdict needs one of
// those bounds to end moves fake past it while the step it bounds is in flight. It is the one rig
// whose configuration clock a row moves (heldBounds). Its Now stands where the row started fake but
// for the row's moves, and a handover schedules a lane's pause on that Now (handOverKeptLanes), so
// a pause would never end there: a row given it reaches none, since each of its handovers walks a
// lane no other walk holds and meets no failure.
func crashDeliveryClock(fake *clocktest.Fake) crashRigOption {
	return func(s *crashRigSettings) { s.deliveryClock = fake }
}

// crashStoreOrder has the rig hold its record of the first forward of the listener's that the stream
// stores (recordStores) until a reader of the listener has asked the rig for that forward's store
// time (storedAt), so the reader asks before the record whatever the machine's scheduling.
func crashStoreOrder(order *storeOrder) crashRigOption {
	return func(s *crashRigSettings) { s.storeOrder = order }
}

// storeOrder is the order crashStoreOrder forces: the sequences whose store time a reader asked
// for, and the record it held.
type storeOrder struct {
	held atomic.Bool

	mu      sync.Mutex
	asked   map[uint64]bool
	changed chan struct{}
	// heldSeq is the sequence of the record the order held, and askedFirst whether a reader's
	// question, not the row's end, released it.
	heldSeq    uint64
	askedFirst bool
}

func newStoreOrder() *storeOrder {
	return &storeOrder{asked: map[uint64]bool{}, changed: make(chan struct{})}
}

// ask notes that a reader asked for the store time of the message at seq; a nil order notes
// nothing.
func (o *storeOrder) ask(seq uint64) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.asked[seq] {
		return
	}
	o.asked[seq] = true
	close(o.changed)
	o.changed = make(chan struct{})
}

// hold holds the first record the order sees, that of the forward stored at seq, until a reader
// has asked for seq's store time or ctx ends; a nil order holds nothing.
func (o *storeOrder) hold(ctx context.Context, seq uint64) {
	if o == nil || !o.held.CompareAndSwap(false, true) {
		return
	}
	for {
		o.mu.Lock()
		asked, changed := o.asked[seq], o.changed
		if asked {
			o.heldSeq, o.askedFirst = seq, true
		}
		o.mu.Unlock()
		if asked {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			o.mu.Lock()
			o.heldSeq = seq
			o.mu.Unlock()
			return
		}
	}
}

// heldUntilAsked is the sequence of the record the order held, and whether a reader's question
// released it.
func (o *storeOrder) heldUntilAsked() (uint64, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.heldSeq, o.askedFirst
}

func newCrashRig(t *testing.T, options ...crashRigOption) *crashRig {
	t.Helper()
	return newCrashRigOn(t, testnats.URL(t), options...)
}

// newCrashRigOn is newCrashRig over the server url names, as the NATS user it carries.
func newCrashRigOn(t *testing.T, url string, options ...crashRigOption) *crashRig {
	t.Helper()
	return newCrashRigAs(t, url, url, options...)
}

// newCrashRigAs is newCrashRig over one server as two of its users: the listener's connections as
// the user listenerURL carries, and the row's own - its sessions' stand-ins, its session's
// connection and its view of the session consumers - as the user sessionsURL carries, so a row can
// hold the listener to a grant its sessions and its reads do not share.
func newCrashRigAs(t *testing.T, listenerURL, sessionsURL string, options ...crashRigOption) *crashRig {
	t.Helper()
	var settings crashRigSettings
	for _, option := range options {
		option(&settings)
	}
	client, err := bus.ConnectOwningStream([]string{listenerURL}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := &crashRig{t: t, ctx: testwait.Context(t), url: sessionsURL, clock: &stateClock{}, storeOrder: settings.storeOrder}
	rig.harness = newListenerDeliveryHarnessOn(t, client)
	cfg := &rig.harness.config
	cfg.now = rig.clock.Now
	cfg.edge = settings.edge
	cfg.keptScanMax = settings.keptScanMax
	// Set before the forward is wrapped, since it builds the forward again on the held clock, and
	// before the forwarder, the relays and the role lane below copy the configuration.
	held := newHeldBounds()
	if settings.deliveryClock != nil {
		held = &heldBounds{Fake: settings.deliveryClock}
	}
	holdDeliveryBoundsOn(cfg, held)
	forward := rig.recordStores(cfg.forwardRole)
	cfg.forwardRole = func(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		if hold := rig.hold.Load(); hold != nil {
			(*hold)(item)
		}
		stored, err := forward(subject, item, msgID, timeout, keep, bound)
		if err != nil {
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := stored()
			if after := rig.afterStore.Load(); after != nil && err == nil {
				return (*after)(subject, item, ack)
			}
			return ack, err
		}, nil
	}
	storedAt := rig.storedAt
	cfg.takeoverFaults.storedAt.Store(&storedAt)
	*cfg = wireTestRoleForwarder(t, *cfg)
	delivery, err := connectSessionDelivery([]string{listenerURL},
		inactiveThresholdFor(rig.harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, cfg.logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	// The takeover grant's answer is the session delivery's, as main.go wires it.
	cfg.consumerGrant.set(delivery.holdsConsumerGrant)
	observer, err := bus.ConnectSessionConsumers([]string{sessionsURL}, 0, nil, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	rig.consumers = observer
	rig.deps = &listenerDeps{
		client:    client,
		registry:  rig.harness.registry,
		sessions:  rig.harness.sessions,
		consumers: delivery,
		delivery:  cfg,
		confirmed: newConfirmedRecord(t),
		clock:     settings.routeClock,
	}
	if settings.routeClock == nil {
		holdRouteBounds(rig.deps)
	} else {
		// The row moves its own route clock past the claim's budget; a registration's consumer
		// calls (sessionDelivery.clock), which no such row times, still hold their bound on a
		// clock nothing moves. That is the session delivery's clock: the configuration's own
		// bounds are held above (holdDeliveryBounds), whichever clock the routes are on.
		delivery.clock = clocktest.Held()
	}
	rig.mux = http.NewServeMux()
	registerV1Routes(rig.mux, rig.deps, cfg.machineID, cfg.logger)
	rig.away = http.NewServeMux()
	registerV1Routes(rig.away, rig.deps, "gone-machine", cfg.logger)
	relays, err := startSessionRelays(delivery, *cfg)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(rig.ctx) })
	relays.clock = newRelayBounds()
	relays.setOwned(true)
	// Its client holds its own bounds to the give-up (heldClient), as the rig's other clients do:
	// the lane's open waits for its subscription's flush, which an unheld client bounds by 10 s on
	// the machine's clock.
	roleLane, _, err := bus.ConnectRoleLane([]string{listenerURL}, cfg.machineID, coreNATSDeliveryHandler(*cfg), heldClient(t)...)
	if err != nil {
		t.Fatalf("open the role lane: %v", err)
	}
	t.Cleanup(roleLane.Close)
	rig.roleLane = roleLane
	rig.lane = testnats.Connect(t, sessionsURL)
	t.Cleanup(rig.lane.Close)
	rig.cleanupHandovers(*cfg)
	return rig
}

// recordStores is start, a forward of a listener whose stores the rig reads on the row's clock,
// recording under the stream sequence of each forward the stream stored how far the row's clock
// then ran ahead of the stream's (storedAt). A duplicate names a frame stored earlier, so it
// records nothing. The stream hands a message it stored to the consumers that follow its subject
// without waiting for the acknowledgement it sends the publisher, so a session relay can read a
// forward before its acknowledgement reaches the listener. So each forward is registered in flight
// before it publishes, and its acknowledgement is read and recorded on a goroutine of the rig's
// own, whether or not, and however late, its caller waits; the wait start returns gives that
// goroutine's answer.
func (rig *crashRig) recordStores(start roleForwardStart) roleForwardStart {
	return func(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		recorded := rig.forwardInFlight(subject)
		wait, err := start(subject, item, msgID, timeout, keep, bound)
		if err != nil {
			rig.forwardRecorded(recorded)
			return nil, err
		}
		var ack bus.StoredAck
		var waitErr error
		go func() {
			defer rig.forwardRecorded(recorded)
			ack, waitErr = wait()
			if waitErr == nil && !ack.Duplicate {
				rig.storeOrder.hold(rig.ctx, ack.Sequence)
				rig.storeOffsets.Store(ack.Sequence, rig.clock.Now().Sub(time.Now()))
			}
		}()
		return func() (bus.StoredAck, error) {
			<-recorded
			return ack, waitErr
		}, nil
	}
}

// forwardInFlight registers a forward of the listener's that is about to publish on subject, and
// returns the channel forwardRecorded closes once the rig has read and recorded its
// acknowledgement.
func (rig *crashRig) forwardInFlight(subject string) chan struct{} {
	recorded := make(chan struct{})
	rig.inFlight.Lock()
	defer rig.inFlight.Unlock()
	if rig.inFlight.forwards == nil {
		rig.inFlight.forwards = map[chan struct{}]string{}
	}
	rig.inFlight.forwards[recorded] = subject
	return recorded
}

// forwardRecorded ends the registration forwardInFlight made.
func (rig *crashRig) forwardRecorded(recorded chan struct{}) {
	rig.inFlight.Lock()
	defer rig.inFlight.Unlock()
	delete(rig.inFlight.forwards, recorded)
	close(recorded)
}

// forwardsInFlight is the channel of each forward on subject registered and not yet recorded.
func (rig *crashRig) forwardsInFlight(subject string) []chan struct{} {
	rig.inFlight.Lock()
	defer rig.inFlight.Unlock()
	var on []chan struct{}
	for recorded, published := range rig.inFlight.forwards {
		if published == subject {
			on = append(on, recorded)
		}
	}
	return on
}

// afterStoreOf sets the answer every forward of the listener's gives once the stream answered it
// (afterStore), for the rest of the row.
func (rig *crashRig) afterStoreOf(after func(contracts.Envelope, bus.StoredAck) (bus.StoredAck, error)) {
	rig.afterStoreOnOf(func(_ string, forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		return after(forwarded, ack)
	})
}

// afterStoreOnOf is afterStoreOf for a row that tells forwards apart by the subject they were
// published on: the stream answers a message id it already holds as a duplicate of that message
// wherever it is stored, so the answer alone does not say where a forward was sent.
func (rig *crashRig) afterStoreOnOf(after func(subject string, forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error)) {
	rig.afterStore.Store(&after)
	rig.t.Cleanup(func() { rig.afterStore.Store(nil) })
}

// storedAt is the listener's read of the time the stream stored the message at seq, which the
// stream answered as at (takeoverFaultHooks.storedAt): at moved by the offset recordStores recorded
// for a forward of the rig's listener, so a forward stored while the row held the clock ahead is
// as late by the stream's time as by the listener's, and at itself for every other message, a
// forward of another listener (routesOf) among them. An envelope's issued_at keeps the real clock
// (contracts.NowMillis), so an envelope built after the row moved the clock, and stored by this
// listener, reads as stored that much after it was issued.
//
// A reader holds only a message the stream already stored, and each forward of the rig's listener
// is registered before it publishes, so where seq has no record yet it waits for the forwards in
// flight on subject at the question, then looks again: seq then has its record if it is such a
// forward, whether the reader or the forward's acknowledgement came first. Every reader names the
// subject the message was stored on (withStoredAt, readStoredFrame), and waits for no other
// subject's forwards, so a forward whose acknowledgement never comes holds only readers of its own
// subject, and those only until the row ends (rig.ctx).
func (rig *crashRig) storedAt(subject string, seq uint64, at time.Time) time.Time {
	rig.storeOrder.ask(seq)
	if offset, ok := rig.storeOffsets.Load(seq); ok {
		return at.Add(offset.(time.Duration))
	}
	for _, recorded := range rig.forwardsInFlight(subject) {
		select {
		case <-recorded:
		case <-rig.ctx.Done():
			return at
		}
	}
	if offset, ok := rig.storeOffsets.Load(seq); ok {
		return at.Add(offset.(time.Duration))
	}
	return at
}

// cfg is the listener's configuration, as its routes, its relays and its sweep read it.
func (rig *crashRig) cfg() listenerDeliveryHandlerConfig { return rig.harness.config }

// anotherListener is a second listener of the deployment over the same stream - another task, or
// this one started again - with a connection, caches and guards of its own, on the row's clock,
// its own bounds held on a clock of its own that nothing moves (holdDeliveryBounds), as a second
// process has its own, and its session registry on the rig's session clock, so it judges each
// session the rig's registry stamped as the rig's registry does. It shares the rig's takeover
// seams, since a row's fault is a point every listener of the deployment passes.
func (rig *crashRig) anotherListener() listenerDeliveryHandlerConfig {
	rig.t.Helper()
	cfg := newListenerDeliveryHarnessAt(rig.t, setupPublishTestClient(rig.t), rig.harness.sessionClock.Now, nil).config
	cfg.now = rig.clock.Now
	cfg.takeoverFaults = rig.harness.config.takeoverFaults
	cfg.keptScanMax = rig.harness.config.keptScanMax
	holdDeliveryBounds(&cfg)
	rig.cleanupHandovers(cfg)
	return wireTestRoleForwarder(rig.t, cfg)
}

func (rig *crashRig) send(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(recorder, request)
	return recorder
}

// register registers sessionID in consumer mode at epoch through mux.
func (rig *crashRig) register(mux *http.ServeMux, sessionID, epoch string) {
	rig.t.Helper()
	if recorder := rig.send(mux, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, epoch)); recorder.Code != http.StatusOK {
		rig.t.Fatalf("register %s at %s: status %d %s", sessionID, epoch, recorder.Code, recorder.Body.String())
	}
}

// relayed is a session this listener relays: its stand-in, which answers each frame as answer
// says, and its registration through the listener's own routes.
func (rig *crashRig) relayed(sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	rig.t.Helper()
	standIn := startSessionStandIn(rig.t, rig.url, sessionID, answer)
	rig.register(rig.mux, sessionID, "epoch-1")
	return standIn
}

// gone registers sessionID through the routes of the machine whose listener is gone.
func (rig *crashRig) gone(sessionID string) {
	rig.t.Helper()
	rig.register(rig.away, sessionID, "epoch-1")
}

// claimThrough is sessionID's outright claim of role through mux, naming instance as its process
// when it is not empty (postRoleClaim). It touches no testing.T, so a row may make it on a
// goroutine of its own.
func (rig *crashRig) claimThrough(mux *http.ServeMux, sessionID, role, instance string) *httptest.ResponseRecorder {
	return postRoleClaim(mux, sessionID, role, instance, false)
}

func (rig *crashRig) claim(mux *http.ServeMux, sessionID, role string) {
	rig.t.Helper()
	grantRoleClaim(rig.t, mux, sessionID, role, "", false)
}

// release hands role back for sessionID's process instance through the unsubscribe route, and
// fails the row unless the role then has no claim (releaseRoleThrough).
func (rig *crashRig) release(sessionID, role, instance string) {
	rig.t.Helper()
	releaseRoleThrough(rig.t, rig.mux, rig.harness.registry, sessionID, role, instance)
}

// holder is the session role's claim record names, as the role bucket holds it.
func (rig *crashRig) holder(role string) string {
	rig.t.Helper()
	claim, err := rig.harness.registry.RoleClaim(rig.ctx, role)
	if err != nil {
		rig.t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim.HolderSessionID
}

// crashPublished is the publish route's answer to a role publish.
type crashPublished struct {
	status    int
	raw       string
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
	Holder    string `json:"holder"`
	Kept      bool   `json:"kept"`
}

// crashSender is the session every publish of the crash rig names as its sender.
const crashSender = "ses_crash_sender"

// publish publishes message to role's topic through the publish route from crashSender, a session
// that holds no role here: a publish that names no session is refused, not kept, when no live
// session holds the role (roleSend.noHolder), and the rows read a kept copy.
func (rig *crashRig) publish(role, message string) crashPublished {
	rig.t.Helper()
	body, err := json.Marshal(roleMessage(role, crashSender, message))
	if err != nil {
		rig.t.Fatal(err)
	}
	recorder := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
	answer := crashPublished{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		rig.t.Fatalf("decode the publish answer %s: %v", answer.raw, err)
	}
	return answer
}

// sendTo publishes n messages to role through the publish route, each answered 200 for holder and
// so stored on holder's own subject, and returns their event ids.
func (rig *crashRig) sendTo(holder, role string, n int, what string) []string {
	rig.t.Helper()
	events := make([]string, 0, n)
	for i := range n {
		answer := rig.publish(role, fmt.Sprintf("%s %d", what, i+1))
		if answer.status != http.StatusOK || answer.Holder != holder || answer.Kept {
			rig.t.Fatalf("publish to %s: status %d %s; want 200 stored for %s", role, answer.status, answer.raw, holder)
		}
		events = append(events, answer.EventID)
	}
	return events
}

// onLane publishes a role message on role's lane over core NATS, as a session does, and returns it.
func (rig *crashRig) onLane(role, message string) contracts.Envelope {
	rig.t.Helper()
	item := publishRoleMessage(rig.t, rig.lane, role, message)
	if err := rig.lane.Flush(); err != nil {
		rig.t.Fatalf("flush the role publish: %v", err)
	}
	return item
}

// lateForward stores on previous's own subject a forward of a new role message of role - its
// envelope under the forward mark, under the forward's message id - as a forward that resolved
// previous before the claim moved is stored when the stream takes it late, and returns its event id.
func (rig *crashRig) lateForward(previous, role, message string) string {
	rig.t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	subject := contracts.LegacyAgentSubject(previous)
	forward, msgID := lateForwardOf(subject, item)
	if err := rig.harness.client.PublishStoredAs(rig.ctx, subject, forward, msgID); err != nil {
		rig.t.Fatalf("store the late forward on %s: %v", subject, err)
	}
	return item.EventID
}

// storeToSession stores n messages to sessionID itself on its own subject: no role message among them.
func (rig *crashRig) storeToSession(sessionID string, n int) {
	rig.t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	js, err := rig.lane.JetStream(testnats.MaxWait(rig.t))
	if err != nil {
		rig.t.Fatalf("open JetStream: %v", err)
	}
	for i := range n {
		data, err := json.Marshal(newEnvelope("agent", subject, fmt.Sprintf("to the session %d", i+1)))
		if err != nil {
			rig.t.Fatal(err)
		}
		if _, err := js.PublishAsync(subject, data); err != nil {
			rig.t.Fatalf("store a message to %s: %v", sessionID, err)
		}
	}
	testwait.Receive(rig.t, fmt.Sprintf("the stream's acknowledgement of the %d messages stored to %s", n, sessionID), js.PublishAsyncComplete())
}

// stored is every envelope the stream holds on subject, in stream order (storedEnvelopesFrom).
func (rig *crashRig) stored(subject string) []storedEnvelope {
	rig.t.Helper()
	return storedEnvelopesFrom(rig.t, rig.ctx, rig.harness.client, subject, 1)
}

// events is the event id of each envelope the stream holds on subject, in stream order.
func (rig *crashRig) events(subject string) []string {
	rig.t.Helper()
	held := rig.stored(subject)
	events := make([]string, len(held))
	for i, stored := range held {
		events[i] = stored.item.EventID
	}
	return events
}

// kept is the event id of each copy on role's kept lane, in stream order.
func (rig *crashRig) kept(role string) []string {
	rig.t.Helper()
	return rig.events(bus.KeptRoleSubject(role))
}

// seqOn is the stream sequence of eventID's envelope on subject.
func (rig *crashRig) seqOn(subject, eventID string) uint64 {
	rig.t.Helper()
	for _, stored := range rig.stored(subject) {
		if stored.item.EventID == eventID {
			return stored.seq
		}
	}
	rig.t.Fatalf("the stream holds no event %s on %s", eventID, subject)
	return 0
}

// awaitStored waits for an envelope of eventID on subject and returns the first, in stream order,
// with the test binary's deadline as its only bound (testwait.Until), whose failure names every
// event subject held. Each poll reads only what subject stored since the one before it.
func (rig *crashRig) awaitStored(subject, eventID, what string) storedEnvelope {
	rig.t.Helper()
	var found storedEnvelope
	var seen []string
	next := uint64(1)
	testwait.Until(rig.t, fmt.Sprintf("%s: event %s on %s", what, eventID, subject), func() ([]string, bool) {
		for _, stored := range storedEnvelopesFrom(rig.t, rig.ctx, rig.harness.client, subject, next) {
			if stored.item.EventID == eventID {
				found = stored
				return nil, true
			}
			seen = append(seen, stored.item.EventID)
			next = stored.seq + 1
		}
		return seen, false
	})
	return found
}

// crashRecord is a takeover record as the stream holds it on its own subject.
type crashRecord struct {
	subject   string
	written   time.Time
	Role      string `json:"role"`
	Previous  string `json:"previous"`
	ClaimedAt int64  `json:"claimed_at"`
	Next      uint64 `json:"next"`
	Finished  bool   `json:"finished"`
}

// records is the newest record on each takeover subject of role taken from previous, read from the
// stream by the subjects' literal prefix, sorted by subject.
func (rig *crashRig) records(role, previous string) []crashRecord {
	rig.t.Helper()
	js := rig.harness.client.JS()
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: crashTakeoverLane + role + "." + previous + ".>"})
	if err != nil {
		rig.t.Fatalf("read the takeover subjects of %s from %s: %v", role, previous, err)
	}
	subjects := slices.Sorted(maps.Keys(info.State.Subjects))
	records := make([]crashRecord, 0, len(subjects))
	for _, subject := range subjects {
		msg, err := js.GetLastMsg(bus.Stream, subject)
		if err != nil {
			rig.t.Fatalf("read the record on %s: %v", subject, err)
		}
		record := crashRecord{subject: subject, written: msg.Time}
		if err := json.Unmarshal(msg.Data, &record); err != nil {
			rig.t.Fatalf("decode the record on %s: %v", subject, err)
		}
		records = append(records, record)
	}
	return records
}

// onlyRecord is the one takeover record of role taken from previous.
func (rig *crashRig) onlyRecord(role, previous string) crashRecord {
	rig.t.Helper()
	records := rig.records(role, previous)
	if len(records) != 1 {
		rig.t.Fatalf("the stream holds %d takeover records of %s from %s: %+v; want one", len(records), role, previous, records)
	}
	return records[0]
}

// idle waits until no handover of role is under way on cfg's listener (awaitKeptHandoversIdle,
// roleKeepGuards.idle): a claim's own handover, say, whose goroutine has not yet taken the role's
// guard, or has and has not ended. Waiting for the guard alone returned before such a goroutine
// took it, and the row then read a takeover record its pass went on to write over (cmd/listener
// TestAPassCannotWriteOverARecordAnotherPassMoved, envoy-go-race job 139604119157).
func (rig *crashRig) idle(cfg listenerDeliveryHandlerConfig, role string) {
	rig.t.Helper()
	awaitKeptHandoversIdle(rig.t, &cfg, role)
}

// idle reports whether no handover of role is under way on the listener g belongs to: none was
// started in a goroutine of its own and has yet to return (begin), and none holds role's guard,
// as the sweep's does while it runs. The guard alone reads free both before a started handover's
// goroutine takes it and after the handover ends; the count of started ones tells the two apart.
func (g *roleKeepGuards) idle(role string) bool {
	if count, ok := g.started.Load(role); ok && count.(*atomic.Int64).Load() > 0 {
		return false
	}
	release, free := g.tryHold(role)
	if free {
		release()
	}
	return free
}

// sweep runs one pass of cfg's kept-lane sweep (sweepOnce) once cfg is idle for role: the sweep
// passes over a role whose guard a handover holds.
func (rig *crashRig) sweep(cfg listenerDeliveryHandlerConfig, role string) {
	rig.t.Helper()
	rig.idle(cfg, role)
	sweepOnce(rig.ctx, cfg)
}

// holdForward makes the forward of a role message whose summary is summary wait inside the
// listener's forward, and so at the head of its holder's queue, until release; held is closed
// once one waits. The release runs at the row's end in any case.
func (rig *crashRig) holdForward(summary string) (held <-chan struct{}, release func()) {
	return rig.holdForwardOf(func(item contracts.Envelope) bool { return item.PayloadSummary == summary })
}

// holdForwardOf is holdForward for every forward whose envelope matches.
func (rig *crashRig) holdForwardOf(matches func(contracts.Envelope) bool) (held <-chan struct{}, release func()) {
	waiting, gate := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	hold := func(item contracts.Envelope) {
		if !matches(item) {
			return
		}
		heldOnce.Do(func() { close(waiting) })
		<-gate
	}
	rig.hold.Store(&hold)
	release = func() { releaseOnce.Do(func() { close(gate) }) }
	rig.t.Cleanup(release)
	rig.releaseGates = append(rig.releaseGates, release)
	return waiting, release
}

// renewEveryTry sets the seam before each try of a claim of role to write a renewal of the role's
// claim - the record read and written back with a fresh renewed_at, which moves the bucket's
// revision - so the try's write meets a conflict. A try past the second comes only once the
// writes of the two before it each met their renewal; it writes its renewal too and then waits in
// the seam until release, and held is closed once one waits. So the row moves the claim route's
// clock past the claim's budget while the claim still tries, and then releases the try, whose
// write finds the claim's tries ended. The release runs at the row's end in any case. It returns
// how many tries there were and the first renewal that failed.
func (rig *crashRig) renewEveryTry(role string) (tries *atomic.Int32, failed *atomic.Pointer[error], held <-chan struct{}, release func()) {
	rig.t.Helper()
	bucket, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		rig.t.Fatalf("open the role bucket: %v", err)
	}
	tries, failed = &atomic.Int32{}, &atomic.Pointer[error]{}
	waiting, gate := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	setTakeoverFaults(rig.t, rig.harness.config, takeoverFaultSet{beforeClaimTry: func(r, _ string) error {
		if r != role {
			return nil
		}
		n := tries.Add(1)
		if err := crashRenew(bucket, role); err != nil {
			failed.CompareAndSwap(nil, &err)
		}
		if n > 2 {
			heldOnce.Do(func() { close(waiting) })
			<-gate
		}
		return nil
	}})
	release = func() { releaseOnce.Do(func() { close(gate) }) }
	rig.t.Cleanup(release)
	rig.releaseGates = append(rig.releaseGates, release)
	return tries, failed, waiting, release
}

// claimPastItsBudget is sessionID's outright claim of role through the listener's own routes,
// made on a goroutine of its own while every try meets a renewal (renewEveryTry, whose held and
// release it takes), ended by its budget on routeClock, the routes' clock (crashRouteClock): once a
// try past the second waits in the seam and the route has armed its budget (sendRequestBudget) on
// routeClock, it moves routeClock past that budget, releases the try, and returns the claim's
// answer. routeClock is a clocktest.New fake nothing moved before, so its moment is the one the
// budget was armed at.
func (rig *crashRig) claimPastItsBudget(routeClock *clocktest.Fake, sessionID, role string, held <-chan struct{}, release func()) *httptest.ResponseRecorder {
	rig.t.Helper()
	armedAt := routeClock.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.claimThrough(rig.mux, sessionID, role, "") }()
	testwait.Receive(rig.t, "a try of "+sessionID+"'s claim of "+role+" after two whose writes each met a renewal, waiting in the seam", held)
	routeClock.AwaitArmedAt(rig.t, "the claim route's budget (sendRequestBudget) armed on the routes' clock", armedAt.Add(sendRequestBudget))
	routeClock.Advance(sendRequestBudget)
	release()
	return testwait.Receive(rig.t, sessionID+"'s claim of "+role+" answering once its budget ended", answered)
}

// crashRenew writes role's claim back with its renewal stamped now on the wall clock, which is at
// or ahead of the still clock the harness's registry weighs a renewal by
// (listenerDeliveryHarness.sessionClock), so the claim reads renewed there. The rows that call it
// turn on the write's revision, not on the renewal's age.
func crashRenew(bucket natsgo.KeyValue, role string) error {
	entry, err := bucket.Get(role)
	if err != nil {
		return err
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		return err
	}
	claim.RenewedAt = time.Now().UnixMilli()
	record, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	_, err = bucket.Update(role, record, entry.Revision())
	return err
}

// crashAnswerReceived answers a frame received and nothing more: the session took it and has not
// read it, so it stays unacknowledged on the session's consumer.
func crashAnswerReceived(relayedFrame) []string { return []string{relayReplyReceived} }

// crashKeptCopy is a frame that is a kept lane copy's forward, which carries the time it was kept.
func crashKeptCopy(frame relayedFrame) bool { return frame.item.KeptAt != nil }

// crashAwaitEvents reads standIn's frames until a frame of each of want that counts (counts, or
// every frame where it is nil) has arrived, with the test binary's deadline as its only bound
// (testwait.Receive), and returns every frame it read.
func crashAwaitEvents(t *testing.T, standIn *sessionStandIn, want []string, counts func(relayedFrame) bool, what string) []relayedFrame {
	t.Helper()
	missing := map[string]bool{}
	for _, event := range want {
		missing[event] = true
	}
	var got []relayedFrame
	for len(missing) > 0 {
		frame := testwait.Receive(t, fmt.Sprintf("%s: %d of the %d events %v, missing %v; frames that arrived %v",
			what, len(missing), len(want), want, slices.Sorted(maps.Keys(missing)), frameEvents(got)), standIn.frames)
		got = append(got, frame)
		if counts == nil || counts(frame) {
			delete(missing, frame.item.EventID)
		}
	}
	return got
}

// throughHandover returns every frame standIn, sessionID's process on this listener's relay,
// receives before a marker, a message stored on sessionID's own subject once no handover of role
// runs on the listener (crashRig.idle): the proof that a frame a row forbids did not come, with no
// quiet window. Every copy a handover forwards to sessionID is stored on that subject before the
// handover ends, and a publish route's forward before the route answers, and the relay sends the
// subject in stream order, so each frame any of them sent sessionID before the marker arrives
// before it. A first marker comes before the wait for the handovers: the relay reads sessionID's
// consumer in order and is done with a frame before it reads the next, so once that marker
// arrived the relay has judged every frame stored before it - a frame of a role another session
// holds among them, which it copies to the role's kept lane, acknowledges and starts a handover
// for (sessionRelays.takeOverFrame) - and the wait then sees that handover. A frame that comes
// from another listener's relay or handover is not covered: each caller's sessions are relayed
// here and their handovers run here.
func (rig *crashRig) throughHandover(standIn *sessionStandIn, sessionID, role string) []relayedFrame {
	rig.t.Helper()
	frames := rig.throughMarker(standIn, sessionID)
	rig.idle(rig.cfg(), role)
	return append(frames, rig.throughMarker(standIn, sessionID)...)
}

// throughMarker stores a marker on sessionID's own subject and returns every frame standIn,
// sessionID's process, receives before it, with the test binary's deadline as its only bound
// (testwait.Receive).
func (rig *crashRig) throughMarker(standIn *sessionStandIn, sessionID string) []relayedFrame {
	rig.t.Helper()
	marker := rig.storeMarker(sessionID)
	var frames []relayedFrame
	for {
		frame := testwait.Receive(rig.t, fmt.Sprintf("%s to receive the marker %s stored on its own subject; frames before it %v", sessionID, marker, frameEvents(frames)), standIn.frames)
		if frame.item.EventID == marker {
			return frames
		}
		frames = append(frames, frame)
	}
}

// heardThroughHandover is throughHandover for a stand-in whose frames hear drains into heard: it
// returns once heard holds a first marker stored on sessionID's own subject and then, stored once
// no handover of role runs on the listener, a second. heard keeps the order the frames arrived in,
// so it then holds every frame sessionID was sent before the second marker, and a row counts in it
// what a handover so far sent sessionID, a copy sent twice among it.
func (rig *crashRig) heardThroughHandover(heard *heardFrames, sessionID, role string) {
	rig.t.Helper()
	first := rig.storeMarker(sessionID)
	heard.awaitEach(rig.t, sessionID+" to receive the marker "+first+" stored on its own subject", first)
	rig.idle(rig.cfg(), role)
	second := rig.storeMarker(sessionID)
	heard.awaitEach(rig.t, sessionID+" to receive the marker "+second+" stored on its own subject once no handover of role "+role+" ran", second)
}

// storeMarker stores a message to sessionID itself on its own subject, no role message, and
// returns its event id.
func (rig *crashRig) storeMarker(sessionID string) string {
	rig.t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	marker := newEnvelope("agent", subject, "a marker to "+sessionID)
	if err := rig.harness.client.PublishStoredAs(rig.ctx, subject, marker, marker.EventID); err != nil {
		rig.t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker.EventID
}

// crashRequireOneEach fails the row unless events holds each of want exactly once and nothing else.
func crashRequireOneEach(t *testing.T, what string, events, want []string) {
	t.Helper()
	counts := map[string]int{}
	for _, event := range events {
		counts[event]++
	}
	for _, event := range want {
		if counts[event] != 1 {
			t.Fatalf("%s holds %v; want each of %v exactly once", what, events, want)
		}
	}
	if len(events) != len(want) {
		t.Fatalf("%s holds %v; want each of %v exactly once and nothing else", what, events, want)
	}
}

// cleanupHandovers is registered after each listener's clients and caches. It releases shared
// fixture gates and joins only that listener before its resources close. An earlier listener's
// handover may wait on a test-local cleanup registered before this listener; joining that earlier
// listener here would prevent its gate's cleanup from running.
func (rig *crashRig) cleanupHandovers(cfg listenerDeliveryHandlerConfig) {
	rig.t.Cleanup(func() {
		for _, release := range rig.releaseGates {
			release()
		}
		cfg.roleKeepDrains.end()
		if !cfg.roleKeepDrains.await(rig.ctx) {
			rig.t.Error("an admitted handover did not return before the crash rig closed its clients and caches")
		}
		cfg.registry.StopWatch()
		cfg.sessions.StopWatch()
	})
}
