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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crashTakeoverLane = "notifications.envoy.takeover."

type crashRig struct {
	t            *testing.T
	ctx          context.Context
	url          string
	clock        *stateClock
	harness      listenerDeliveryHarness
	deps         *listenerDeps
	mux          *http.ServeMux
	away         *http.ServeMux
	consumers    *bus.SessionConsumers
	lane         *natsgo.Conn
	hold         atomic.Pointer[func(contracts.Envelope)]
	storeOffsets sync.Map
	inFlight     struct {
		sync.Mutex
		forwards map[chan struct{}]string
	}
	storeOrder   *storeOrder
	afterStore   atomic.Pointer[func(string, contracts.Envelope, bus.StoredAck) (bus.StoredAck, error)]
	releaseGates []func()
	roleLane     *bus.Client
}

type crashRigSettings struct {
	keptScanMax   int
	routeClock    clock.Clock
	edge          *edgeGrant
	deliveryClock *clocktest.Fake
	storeOrder    *storeOrder
}

type crashRigOption func(*crashRigSettings)

func crashKeptScanMax(n int) crashRigOption {
	return func(s *crashRigSettings) { s.keptScanMax = n }
}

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

func newCrashRigOn(t *testing.T, url string, options ...crashRigOption) *crashRig {
	t.Helper()
	return newCrashRigAs(t, url, url, options...)
}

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
	held := newHeldBounds()
	if settings.deliveryClock != nil {
		held = &heldBounds{Fake: settings.deliveryClock}
	}
	holdDeliveryBoundsOn(cfg, held)
	forward := rig.recordStores(cfg.forwardRole)
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		if hold := rig.hold.Load(); hold != nil {
			(*hold)(item)
		}
		stored, err := forward(ctx, subject, item, msgID, timeout, keep, bound)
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
		delivery.clock = clocktest.Held()
	}
	rig.mux = http.NewServeMux()
	registerV1Routes(rig.mux, rig.deps, cfg.machineID, cfg.logger)
	rig.away = http.NewServeMux()
	registerV1Routes(rig.away, rig.deps, "gone-machine", cfg.logger)
	relays, err := startSessionRelays(delivery, *cfg, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(rig.ctx) })
	relays.clock = newRelayBounds()
	relays.setOwned(true)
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

func (rig *crashRig) recordStores(start roleForwardStart) roleForwardStart {
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		recorded := rig.forwardInFlight(subject)
		wait, err := start(ctx, subject, item, msgID, timeout, keep, bound)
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

func (rig *crashRig) forwardRecorded(recorded chan struct{}) {
	rig.inFlight.Lock()
	defer rig.inFlight.Unlock()
	delete(rig.inFlight.forwards, recorded)
	close(recorded)
}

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

func (rig *crashRig) cfg() listenerDeliveryHandlerConfig { return rig.harness.config }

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

func (rig *crashRig) register(mux *http.ServeMux, sessionID, epoch string) {
	rig.t.Helper()
	if recorder := rig.send(mux, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(sessionID, epoch)); recorder.Code != http.StatusOK {
		rig.t.Fatalf("register %s at %s: status %d %s", sessionID, epoch, recorder.Code, recorder.Body.String())
	}
}

func (rig *crashRig) relayed(sessionID string, answer func(relayedFrame) []string) *sessionStandIn {
	rig.t.Helper()
	standIn := startSessionStandIn(rig.t, rig.url, sessionID, answer)
	rig.register(rig.mux, sessionID, "epoch-1")
	return standIn
}

func (rig *crashRig) gone(sessionID string) {
	rig.t.Helper()
	rig.register(rig.away, sessionID, "epoch-1")
}

func (rig *crashRig) claimThrough(mux *http.ServeMux, sessionID, role, instance string) *httptest.ResponseRecorder {
	return postRoleClaim(mux, sessionID, role, instance, false)
}

func (rig *crashRig) claim(mux *http.ServeMux, sessionID, role string) {
	rig.t.Helper()
	grantRoleClaim(rig.t, mux, sessionID, role, "", false)
}

func (rig *crashRig) release(sessionID, role, instance string) {
	rig.t.Helper()
	releaseRoleThrough(rig.t, rig.mux, rig.harness.registry, sessionID, role, instance)
}

func (rig *crashRig) holder(role string) string {
	rig.t.Helper()
	claim, err := rig.harness.registry.RoleClaim(rig.ctx, role)
	if err != nil {
		rig.t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim.HolderSessionID
}

type crashPublished struct {
	status    int
	raw       string
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
	Holder    string `json:"holder"`
	Kept      bool   `json:"kept"`
}

const crashSender = "ses_crash_sender"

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

func (rig *crashRig) onLane(role, message string) contracts.Envelope {
	rig.t.Helper()
	item := publishRoleMessage(rig.t, rig.lane, role, message)
	if err := rig.lane.Flush(); err != nil {
		rig.t.Fatalf("flush the role publish: %v", err)
	}
	return item
}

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

func (rig *crashRig) stored(subject string) []storedEnvelope {
	rig.t.Helper()
	return storedEnvelopesFrom(rig.t, rig.ctx, rig.harness.client, subject, 1)
}

func (rig *crashRig) events(subject string) []string {
	rig.t.Helper()
	held := rig.stored(subject)
	events := make([]string, len(held))
	for i, stored := range held {
		events[i] = stored.item.EventID
	}
	return events
}

func (rig *crashRig) kept(role string) []string {
	rig.t.Helper()
	return rig.events(bus.KeptRoleSubject(role))
}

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

type crashRecord struct {
	subject   string
	written   time.Time
	Role      string `json:"role"`
	Previous  string `json:"previous"`
	ClaimedAt int64  `json:"claimed_at"`
	Next      uint64 `json:"next"`
	Finished  bool   `json:"finished"`
}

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

func (rig *crashRig) onlyRecord(role, previous string) crashRecord {
	rig.t.Helper()
	records := rig.records(role, previous)
	if len(records) != 1 {
		rig.t.Fatalf("the stream holds %d takeover records of %s from %s: %+v; want one", len(records), role, previous, records)
	}
	return records[0]
}

func (rig *crashRig) idle(cfg listenerDeliveryHandlerConfig, role string) {
	rig.t.Helper()
	testwait.Until(rig.t, "no handover of role "+role+" under way on the listener", func() (bool, bool) {
		idle := cfg.roleKeepDrains.idle(role)
		return idle, idle
	})
}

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

func (rig *crashRig) sweep(cfg listenerDeliveryHandlerConfig, role string) {
	rig.t.Helper()
	rig.idle(cfg, role)
	sweepOnce(rig.ctx, cfg)
}

func (rig *crashRig) holdForward(summary string) (held <-chan struct{}, release func()) {
	return rig.holdForwardOf(func(item contracts.Envelope) bool { return item.PayloadSummary == summary })
}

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

func crashAnswerReceived(relayedFrame) []string { return []string{bus.RelayReplyReceived} }

func crashKeptCopy(frame relayedFrame) bool { return frame.item.KeptAt != nil }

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

func (rig *crashRig) throughHandover(standIn *sessionStandIn, sessionID, role string) []relayedFrame {
	rig.t.Helper()
	frames := rig.throughMarker(standIn, sessionID)
	rig.idle(rig.cfg(), role)
	return append(frames, rig.throughMarker(standIn, sessionID)...)
}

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

func (rig *crashRig) heardThroughHandover(heard *heardFrames, sessionID, role string) {
	rig.t.Helper()
	first := rig.storeMarker(sessionID)
	heard.awaitEach(rig.t, sessionID+" to receive the marker "+first+" stored on its own subject", first)
	rig.idle(rig.cfg(), role)
	second := rig.storeMarker(sessionID)
	heard.awaitEach(rig.t, sessionID+" to receive the marker "+second+" stored on its own subject once no handover of role "+role+" ran", second)
}

func (rig *crashRig) storeMarker(sessionID string) string {
	rig.t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	marker := newEnvelope("agent", subject, "a marker to "+sessionID)
	if err := rig.harness.client.PublishStoredAs(rig.ctx, subject, marker, marker.EventID); err != nil {
		rig.t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker.EventID
}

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
