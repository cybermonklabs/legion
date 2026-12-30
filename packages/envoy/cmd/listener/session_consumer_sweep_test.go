package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	sweepSessionWindow = time.Minute
	sweepRecordTTL     = time.Minute
	sweepLapse         = 10 * time.Minute
)

type sweepRig struct {
	*sessionConsumerRig
	sweep *sessionConsumerSweep
	now   *stateClock
	url   string
	inbox string
}

func newSweepRig(t *testing.T) *sweepRig { return newSweepRigKeeping(t, sweepRecordTTL) }

func newSweepRigKeeping(t *testing.T, ttl time.Duration) *sweepRig {
	t.Helper()
	url := testnats.URL(t)
	return newSweepRigVia(t, url, url, ttl, &stateClock{})
}

func newSweepRigVia(t *testing.T, url, deliveryURL string, ttl time.Duration, now *stateClock, credentials ...bus.ConnectOption) *sweepRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1)}, credentials...)...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	inbox := "_SWEEP_" + id.New()
	rig := sweepOver(newSessionConsumerRigWithConnectionsAt(t, client, url, deliveryURL,
		credentials, append([]bus.ConnectOption{bus.WithInboxPrefix(inbox)}, credentials...),
		now.Now, sweepSessionOptions(ttl)...), now)
	rig.url, rig.inbox = url, inbox
	return rig
}

func sweepSessionOptions(ttl time.Duration) []session.SessionRegistryOption {
	return []session.SessionRegistryOption{
		session.WithSessionTTL(ttl),
		session.WithSessionLiveWindow(sweepSessionWindow),
		session.WithSessionGoneHorizon(sweepSessionWindow),
	}
}

func sweepOver(rig *sessionConsumerRig, now *stateClock) *sweepRig {
	relays := &sessionRelays{}
	relays.owned.Store(true)
	return &sweepRig{
		sessionConsumerRig: rig,
		sweep:              newSessionConsumerSweep(nil, rig.deps.consumers, rig.harness.sessions, rig.deps, relays, rig.harness.config.logger),
		now:                now,
	}
}

func (rig *sweepRig) register(t *testing.T, sessionID string) {
	t.Helper()
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.requireConsumer(t, sessionID)
}

func (rig *sweepRig) requireState(t *testing.T, sessionID string, want session.State) {
	t.Helper()
	if _, state := rig.harness.sessions.Lookup(sessionID); state != want {
		t.Fatalf("the registry reads %s as %s, want %s", sessionID, state, want)
	}
}

type coldSessions struct{ sweptSessions }

func (coldSessions) CacheReady() bool { return false }

func TestTheSweepDeletesTheConsumerOfASessionThatEndedWithoutDeregistering(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_ended"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)

	rig.sweep.pass(context.Background())

	rig.requireNoConsumer(t, sessionID)
}

func TestTheSweepKeepsTheConsumerOfALiveSession(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_live"
	rig.register(t, sessionID)
	rig.requireState(t, sessionID, session.Live)

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

func TestTheSweepKeepsTheConsumerOfASessionOnAnotherMachine(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_other_machine"
	rig.register(t, sessionID)
	entry, _ := rig.harness.sessions.Lookup(sessionID)
	entry.MachineID = "other-machine"
	if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("write %s's registration as another machine's listener wrote it: %v", sessionID, err)
	}
	rig.requireState(t, sessionID, session.Live)

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

func TestTheSweepDeletesNothingWhileAnotherTaskHoldsTheDurableBinding(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_unbound_task"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)
	rig.sweep.relays = &sessionRelays{}

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

func TestTheSweepDeletesNothingWhileTheSessionCacheIsNotReady(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_cold_cache"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)
	rig.sweep.sessions = coldSessions{rig.harness.sessions}

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

func TestTheSweepKeepsTheConsumerOfASessionTheBucketStillHolds(t *testing.T) {
	t.Parallel()
	rig := newSweepRigKeeping(t, time.Hour)
	const sessionID = "ses_sweep_bucket_holds"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)
	if _, err := rig.harness.sessions.Refresh(context.Background(), sessionID); err != nil {
		t.Fatalf("the bucket answers no record for %s (%v); this row needs one it still holds", sessionID, err)
	}

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

func heldSweepClock() *stateClock { return &stateClock{at: time.Now().Truncate(time.Millisecond)} }

func (rig *sweepRig) startRelays(t *testing.T, machineID string) *sessionRelays {
	t.Helper()
	config := rig.harness.config
	config.machineID = machineID
	relays, err := startSessionRelays(rig.deps.consumers, config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	rig.sweep = newSessionConsumerSweep(nil, rig.deps.consumers, rig.harness.sessions, rig.deps, relays, rig.harness.config.logger)
	return relays
}

func (rig *sweepRig) awaitTermList(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the relays to hand the sweep the list of the term that started", func() bool {
		rig.sweep.mu.Lock()
		defer rig.sweep.mu.Unlock()
		return !rig.sweep.owed && rig.sweep.termList != nil
	})
}

type sweepLoop struct{ clock *clocktest.Fake }

func newSweepLoopClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 9, 9, 30, 1, 250_000_000, time.UTC))
}

func (rig *sweepRig) startLoop(t *testing.T, clk *clocktest.Fake) *sweepLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	interval := defaultSessionConsumerSweepInterval
	stop := rig.sweep.observeEnds(ctx, rig.harness.sessions)
	done := startSessionConsumerSweep(ctx, clk, rig.deps.consumers, rig.deps, rig.sweep, interval, sweepPhase(rig.inbox, interval))
	t.Cleanup(func() {
		cancel()
		stop()
		testwait.Receive(t, "the sweep's loop to return", done)
	})
	return &sweepLoop{clock: clk}
}

func (l *sweepLoop) intervals(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		armed := l.clock.AwaitArmed(t, fmt.Sprintf("the sweep's loop to wait for its next instant (%d of %d)", i+1, n), 1)
		l.clock.Set(armed[0])
	}
	l.clock.AwaitArmed(t, "the sweep's loop to wait again once its last pass returned", 1)
}

type listWire struct {
	t        *testing.T
	messages chan *natsgo.Msg
	mark     string
	sent     map[string]consumerLists
}

type consumerLists struct{ lists, pages, grantProbes int }

func (c consumerLists) since(before consumerLists) consumerLists {
	return consumerLists{lists: c.lists - before.lists, pages: c.pages - before.pages, grantProbes: c.grantProbes - before.grantProbes}
}

func (c consumerLists) String() string {
	return fmt.Sprintf("%d lists in %d requests, and %d grant probes", c.lists, c.pages, c.grantProbes)
}

func watchConsumerLists(t *testing.T, conn *natsgo.Conn) *listWire {
	t.Helper()
	t.Cleanup(conn.Close)
	wire := &listWire{t: t, messages: make(chan *natsgo.Msg, 1<<16), mark: "sweep.wire." + id.New(), sent: map[string]consumerLists{}}
	for _, subject := range []string{"$JS.API.CONSUMER.LIST.>", wire.mark + ".>"} {
		if _, err := conn.ChanSubscribe(subject, wire.messages); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wire's subscriptions: %v", err)
	}
	return wire
}

func (w *listWire) through(delivery *sessionDelivery, inbox string) consumerLists {
	w.t.Helper()
	mark := w.mark + "." + id.New()
	if err := delivery.consumers.Publish(testwait.Context(w.t), &natsgo.Msg{Subject: mark}); err != nil {
		w.t.Fatalf("publish the wire's mark on the session-consumer connection: %v", err)
	}
	for {
		msg := testwait.Receive(w.t, "the wire's mark "+mark+", published after the lists it counts", w.messages)
		if msg.Subject == mark {
			return w.sent[inbox]
		}
		if strings.HasPrefix(msg.Subject, w.mark+".") {
			continue
		}
		prefix, _, _ := strings.Cut(msg.Reply, ".")
		var request struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			w.t.Fatalf("decode a consumer list request %q: %v", msg.Data, err)
		}
		count := w.sent[prefix]
		switch {
		case request.Offset == math.MaxInt32:
			count.grantProbes++
		case request.Offset == 0:
			count.lists++
			count.pages++
		default:
			count.pages++
		}
		w.sent[prefix] = count
	}
}

func (rig *sweepRig) passCounting(t *testing.T, wire *listWire) consumerLists {
	t.Helper()
	before := wire.through(rig.deps.consumers, rig.inbox)
	rig.sweep.pass(context.Background())
	return wire.through(rig.deps.consumers, rig.inbox).since(before)
}

func (rig *sweepRig) requireCauseKept(t *testing.T, wire *listWire, ended string) {
	t.Helper()
	if sent := rig.passCounting(t, wire); sent.lists != 1 {
		t.Fatalf("the pass after the one that could not finish sent %s, want one list: its cause stands until a pass finishes", sent)
	}
	rig.requireNoConsumer(t, ended)
	if sent := rig.passCounting(t, wire); sent.pages != 0 {
		t.Fatalf("the pass after the one that finished sent %s, want none: no cause stands", sent)
	}
}

type trustedSessions struct{ sweptSessions }

func (trustedSessions) CacheReady() bool { return true }
func (trustedSessions) NeedsRead() bool  { return false }
func (trustedSessions) Servable() error  { return nil }

type silentLeaderKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	silent *atomic.Bool
}

func (kv silentLeaderKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && kv.silent.Load() {
		return nil, errors.New("the session bucket's leader did not answer")
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func lastResumeRecord(t *testing.T, client *bus.Client, sessionID string) uint64 {
	t.Helper()
	msg, err := client.JS().GetLastMsg(bus.Stream, bus.SessionResumeSubject(sessionID))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the resume record of %s: %v", sessionID, err)
	}
	return msg.Sequence
}

func TestTheSweepListsNoConsumerWhileEverySessionLives(t *testing.T) {
	t.Parallel()
	const intervals = 10
	url := testnats.URL(t)
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	type listener struct {
		rig  *sweepRig
		loop *sweepLoop
	}
	var listeners []listener
	for i, machineID := range []string{"test-machine", "sweep-listener-2", "sweep-listener-3"} {
		rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
		clk := newSweepLoopClock()
		rig.deps.consumers.now = clk.Now
		rig.register(t, fmt.Sprintf("ses_sweep_lives_%d", i+1))
		relays := rig.startRelays(t, machineID)
		loop := rig.startLoop(t, clk)
		relays.setOwned(true)
		rig.awaitTermList(t)
		listeners = append(listeners, listener{rig: rig, loop: loop})
	}
	start := newSweepLoopClock().Now()

	for _, l := range listeners {
		for range intervals {
			l.loop.intervals(t, 1)
			l.rig.deps.consumers.holdsConsumerGrant(testwait.Context(t))
		}
	}

	for i, l := range listeners {
		sent := wire.through(l.rig.deps.consumers, l.rig.inbox)
		if sent.lists != 1 || sent.pages != 1 {
			t.Errorf("listener %d sent %s over its start and %d intervals, want the one list of the binding's gain", i+1, sent, intervals)
		}
		if most := 1 + int(l.loop.clock.Now().Sub(start)/noGrantBackoff); sent.grantProbes > most {
			t.Errorf("listener %d sent %d grant probes, want at most %d, one each noGrantBackoff", i+1, sent.grantProbes, most)
		}
		l.rig.requireConsumer(t, fmt.Sprintf("ses_sweep_lives_%d", i+1))
	}
}

func TestTheSweepsFirstPassUsesTheListOfTheDurableBinding(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	const ended, live = "ses_sweep_binding_ended", "ses_sweep_binding_live"
	rig.register(t, ended)
	rig.register(t, live)
	if err := rig.harness.sessions.Delete(testwait.Context(t), ended); err != nil {
		t.Fatalf("delete %s's record: %v", ended, err)
	}
	rig.requireState(t, ended, session.Gone)
	relays := rig.startRelays(t, "test-machine")
	loop := rig.startLoop(t, newSweepLoopClock())
	before := wire.through(rig.deps.consumers, rig.inbox)

	relays.setOwned(true)
	rig.awaitTermList(t)
	loop.intervals(t, 1)

	if sent := wire.through(rig.deps.consumers, rig.inbox).since(before); sent.lists != 1 || sent.pages != 1 {
		t.Fatalf("the gain of the binding and the sweep's first pass sent %s, want the one list the relays make at the gain", sent)
	}
	rig.requireNoConsumer(t, ended)
	rig.requireConsumer(t, live)
	loop.intervals(t, 1)
	if sent := wire.through(rig.deps.consumers, rig.inbox).since(before); sent.pages != 1 {
		t.Fatalf("the start and two intervals sent %s, want the start's one list", sent)
	}
}

type sweepConsumerListPage struct {
	Total     int                       `json:"total"`
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                  `json:"missing,omitempty"`
	Offline   map[string]string         `json:"offline,omitempty"`
}

type sweepConsumerListServer struct {
	page atomic.Pointer[sweepConsumerListPage]
	sent atomic.Int32
}

func newSweepConsumerListServer(t *testing.T) (string, *sweepConsumerListServer) {
	t.Helper()
	_, uri := testnats.StartConfig(t, `mappings {
		"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS": "test.sweep.consumer.list"
	}`, []string{"-js"}, true)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	server := &sweepConsumerListServer{}
	server.page.Store(&sweepConsumerListPage{})
	if _, err := conn.Subscribe("test.sweep.consumer.list", func(msg *natsgo.Msg) {
		server.sent.Add(1)
		data, err := json.Marshal(server.page.Load())
		if err != nil {
			t.Errorf("encode the consumer list page: %v", err)
			return
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("answer the consumer list: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return uri, server
}

func TestTheSweepKeepsItsCauseAfterIncompleteStartupAndPassLists(t *testing.T) {
	t.Parallel()
	uri, server := newSweepConsumerListServer(t)
	rig := newSweepRigVia(t, uri, uri, time.Hour, heldSweepClock())
	ctx := testwait.Context(t)
	const answered, offline = "ses_sweep_partial_answered", "ses_sweep_partial_offline"
	var infos []*jetstream.ConsumerInfo
	for _, sessionID := range []string{answered, offline} {
		rig.register(t, sessionID)
		info, err := rig.consumers.Info(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		infos = append(infos, info)
		if err := rig.harness.sessions.Delete(ctx, sessionID); err != nil {
			t.Fatal(err)
		}
		rig.requireState(t, sessionID, session.Gone)
	}
	server.page.Store(&sweepConsumerListPage{
		Total: 2, Consumers: infos, Missing: []string{infos[1].Name},
		Offline: map[string]string{infos[1].Name: "consumer peers offline"},
	})
	relays := rig.startRelays(t, "test-machine")
	relays.setOwned(true)
	testwait.Eventually(t, "the relays to hand over their partial startup list", func() bool {
		rig.sweep.mu.Lock()
		defer rig.sweep.mu.Unlock()
		return !rig.sweep.owed
	})
	rig.sweep.mu.Lock()
	pending := rig.sweep.pendingLocked()
	rig.sweep.mu.Unlock()
	if !pending {
		t.Fatal("the partial startup list settled the sweep's cause")
	}

	rig.sweep.pass(ctx)
	rig.requireNoConsumer(t, answered)
	rig.requireConsumer(t, offline)
	rig.sweep.mu.Lock()
	pending = rig.sweep.pendingLocked()
	rig.sweep.mu.Unlock()
	if !pending {
		t.Fatal("the incomplete pass settled its cause while the offline consumer still stands")
	}

	server.page.Store(&sweepConsumerListPage{Total: 1, Consumers: infos[1:]})
	rig.sweep.pass(ctx)
	rig.requireNoConsumer(t, offline)
	before := server.sent.Load()
	rig.sweep.pass(ctx)
	if got := server.sent.Load(); got != before {
		t.Fatalf("a pass after complete cleanup sent %d new list requests, want none", got-before)
	}

	rig.sweep.lapsed("")
	server.page.Store(&sweepConsumerListPage{})
	rig.sweep.pass(ctx)
	rig.sweep.mu.Lock()
	pending = rig.sweep.pendingLocked()
	rig.sweep.mu.Unlock()
	if pending {
		t.Fatal("a complete empty scan kept the sweep's cause")
	}
}

func TestTheSweepListsAfterARecordLeavesUnreaped(t *testing.T) {
	t.Parallel()
	t.Run("a refill entirely between intervals", checkSweepRefillRecovery)
	url := testnats.URL(t)
	rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	const lapsing = "ses_sweep_unreaped"
	rig.register(t, lapsing)
	loop := rig.startLoop(t, newSweepLoopClock())
	loop.intervals(t, 2)
	settled := wire.through(rig.deps.consumers, rig.inbox)
	if settled.lists != 1 {
		t.Fatalf("the sweep's first two intervals sent %s, want the first pass's one list", settled)
	}
	rig.now.advance(sweepLapse)

	rig.harness.sessions.PruneLapsed()

	rig.requireState(t, lapsing, session.Gone)
	if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != 0 {
		t.Fatalf("the lapse sent %s at once, want none until the next pass", sent)
	}
	loop.intervals(t, 1)
	if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.lists != 1 || sent.pages != 1 {
		t.Fatalf("the pass after the lapse sent %s, want one list", sent)
	}
	rig.requireNoConsumer(t, lapsing)
	loop.intervals(t, 1)
	if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != 1 {
		t.Fatalf("the passes after the lapse sent %s, want the one list", sent)
	}
}

func TestCausesInOneIntervalCostOneList(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	lapsing := []string{"ses_sweep_cause_1", "ses_sweep_cause_2", "ses_sweep_cause_3"}
	for _, sessionID := range lapsing {
		rig.register(t, sessionID)
	}
	loop := rig.startLoop(t, newSweepLoopClock())
	loop.intervals(t, 1)
	settled := wire.through(rig.deps.consumers, rig.inbox)
	var causes atomic.Int32
	t.Cleanup(rig.harness.sessions.OnLapse(func(string) { causes.Add(1) }))

	rig.now.advance(sweepLapse)
	rig.harness.sessions.PruneLapsed()
	testwait.Until(t, "the cache to report the three lapses", func() (int32, bool) {
		got := causes.Load()
		return got, got == int32(len(lapsing))
	})
	loop.intervals(t, 1)

	if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.lists != 1 || sent.pages != 1 {
		t.Fatalf("three causes in one interval sent %s, want one list", sent)
	}
	for _, sessionID := range lapsing {
		rig.requireNoConsumer(t, sessionID)
	}
	loop.intervals(t, 1)
	if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != 1 {
		t.Fatalf("the passes after the three causes sent %s, want the one list", sent)
	}
}

func TestTheSweepKeepsItsCauseUntilAPassFinishes(t *testing.T) {
	t.Parallel()
	t.Run("a skipped pass with no cause", checkSweepFromNoCause)
	const ended = "ses_sweep_cause_kept"
	list := "$JS.API.CONSUMER.LIST." + bus.Stream
	t.Run("a list that fails", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		relay := testnats.StartUnansweredRelayOn(t, url, list)
		rig := newSweepRigVia(t, url, relay.URL(), sweepRecordTTL, heldSweepClock())
		wire := watchConsumerLists(t, testnats.Connect(t, url))
		rig.register(t, ended)
		rig.now.advance(sweepLapse)
		bound := clocktest.New(time.Now())
		rig.deps.consumers.clock = bound
		relay.Arm(1)

		passed := make(chan struct{})
		go func() {
			defer close(passed)
			rig.sweep.pass(context.Background())
		}()
		testwait.Until(t, "the pass's list to be sent and dropped", func() (int, bool) { return relay.Sent(), relay.Sent() == 1 })
		bound.AwaitArmed(t, "the bound of the pass's list", 1)
		bound.Advance(sessionConsumerCallTimeout)
		testwait.Receive(t, "the pass whose list went unanswered to return", passed)

		rig.requireConsumer(t, ended)
		rig.requireCauseKept(t, wire, ended)
	})
	t.Run("a pass on a copy not to be trusted", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
		wire := watchConsumerLists(t, testnats.Connect(t, url))
		rig.register(t, ended)
		rig.now.advance(sweepLapse)
		trusted := rig.sweep.sessions
		rig.sweep.sessions = coldSessions{trusted}

		if sent := rig.passCounting(t, wire); sent.pages != 0 {
			t.Fatalf("a pass on a cold copy sent %s, want none", sent)
		}

		rig.requireConsumer(t, ended)
		rig.sweep.sessions = trusted
		rig.requireCauseKept(t, wire, ended)
	})
	t.Run("300 consumers of gone sessions against the cap of 256", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
		const sessions, wantRemaining = 300, 44
		ctx := testwait.Context(t)
		for i := range sessions {
			sessionID := fmt.Sprintf("ses_sweep_cap_%03d", i)
			if _, err := rig.deps.consumers.consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
				t.Fatalf("seed consumer of %s: %v", sessionID, err)
			}
		}
		if listed, complete, err := rig.consumers.ListSessionConsumers(ctx); err != nil || !complete || len(listed) != sessions {
			t.Fatalf("before the sweep the stream lists %d session consumers, complete=%t, err=%v; want all %d", len(listed), complete, err, sessions)
		}
		wire := watchConsumerLists(t, testnats.Connect(t, url))

		if sent := rig.passCounting(t, wire); sent.lists != 1 || sent.pages != 2 {
			t.Fatalf("the first pass sent %s, want one list across two pages", sent)
		}

		if listed, complete, err := rig.consumers.ListSessionConsumers(ctx); err != nil || !complete || len(listed) != wantRemaining {
			t.Fatalf("after the first pass the stream lists %d session consumers, complete=%t, err=%v; want all %d", len(listed), complete, err, wantRemaining)
		}
		if sent := rig.passCounting(t, wire); sent.lists != 1 {
			t.Fatalf("the pass after hitting the cap sent %s, want one list: the cause still stands", sent)
		}
		if listed, complete, err := rig.consumers.ListSessionConsumers(ctx); err != nil || !complete || len(listed) != 0 {
			t.Fatalf("after the second pass the stream lists %d session consumers, complete=%t, err=%v; want a complete list with none", len(listed), complete, err)
		}
		if sent := rig.passCounting(t, wire); sent.pages != 0 {
			t.Fatalf("the pass after the one that finished sent %s, want none: no cause stands", sent)
		}
	})
	t.Run("a leader read that does not answer", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
		wire := watchConsumerLists(t, testnats.Connect(t, url))
		rig.register(t, ended)
		rig.now.advance(sweepLapse)
		rig.harness.sessions.StopWatch()
		silent := &atomic.Bool{}
		silent.Store(true)
		swapSessionHandle(t, rig.deps.consumers, rig.harness.sessions, func(old bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(silentLeaderKV{KeyValue: old.Legacy(), leader: old, key: ended, silent: silent}, old.WatchHandle(), old.Streams())
		})
		rig.sweep.sessions = trustedSessions{rig.sweep.sessions}

		if sent := rig.passCounting(t, wire); sent.lists != 1 {
			t.Fatalf("the first pass sent %s, want one list", sent)
		}

		rig.requireConsumer(t, ended)
		silent.Store(false)
		rig.requireCauseKept(t, wire, ended)
	})
	t.Run("a record the bucket still holds", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
		wire := watchConsumerLists(t, testnats.Connect(t, url))
		rig.register(t, ended)
		rig.now.advance(sweepLapse)
		rig.requireState(t, ended, session.Gone)

		if sent := rig.passCounting(t, wire); sent.lists != 1 {
			t.Fatalf("the first pass sent %s, want one list", sent)
		}

		rig.requireConsumer(t, ended)
		if err := rig.harness.sessions.Delete(testwait.Context(t), ended); err != nil {
			t.Fatalf("delete %s's record: %v", ended, err)
		}
		rig.requireCauseKept(t, wire, ended)
	})
	t.Run("a grant the server refuses", func(t *testing.T) {
		t.Parallel()
		seed, public := testnats.User(t)
		allow := natsgrant.Listener("test-machine").Publish
		grant := testnats.StartNkeyGranted(t, public, allow...)
		relay := testnats.StartUnansweredRelayOn(t, grant.URL, list)
		credentials := []bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}
		rig := newSweepRigVia(t, grant.URL, relay.URL(), sweepRecordTTL, heldSweepClock(), credentials...)
		episodes := clocktest.New(time.Now())
		rig.deps.consumers.now = episodes.Now
		rig.register(t, ended)
		rig.now.advance(sweepLapse)
		relay.Arm(0)
		grant.Grant(t, slices.DeleteFunc(slices.Clone(allow), func(subject string) bool { return subject == list })...)

		rig.sweep.pass(context.Background())
		if sent := relay.Sent(); sent != 1 {
			t.Fatalf("the pass under the refused grant sent %d lists, want the one the server refused", sent)
		}
		if !rig.deps.consumers.grantRefused() {
			t.Fatal("the refused list started no refusal episode")
		}
		rig.sweep.pass(context.Background())
		if sent := relay.Sent(); sent != 1 {
			t.Fatalf("the passes sent %d lists, want no call while the refusal stands", sent)
		}
		rig.requireConsumer(t, ended)

		grant.Grant(t, allow...)
		episodes.Advance(noGrantBackoff)
		rig.sweep.pass(context.Background())
		if sent := relay.Sent(); sent != 2 {
			t.Fatalf("the pass after the refusal sent %d lists in all, want 2: its cause stands", sent)
		}
		rig.requireNoConsumer(t, ended)
		rig.sweep.pass(context.Background())
		if sent := relay.Sent(); sent != 2 {
			t.Fatalf("the pass after the one that finished sent %d lists in all, want still 2", sent)
		}
	})
}

func TestAFailedConsumerDeleteIsTriedAgainByNameWithNoList(t *testing.T) {
	t.Parallel()
	const gone, back = "ses_sweep_retry_gone", "ses_sweep_retry_back"
	failDeletes := func(t *testing.T, rig *sweepRig, deleter func()) {
		t.Helper()
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		defer consumers.SetDeleteSendFault(nil)
		deleter()
	}
	reaper := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		rig.now.advance(sweepLapse)
		failDeletes(t, rig, func() {
			reaped := rig.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
				DeleteConsumer: func(ctx context.Context, sessionID string) {
					rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil)
				},
			})
			if reaped != 2 {
				t.Fatalf("the reaper deleted %d records, want both sessions'", reaped)
			}
		})
	}
	cleanStop := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		failDeletes(t, rig, func() {
			rig.deregister(t, gone, "")
			rig.deregister(t, back, "")
		})
	}
	sweepPass := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		for _, sessionID := range []string{gone, back} {
			if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatalf("delete %s's record: %v", sessionID, err)
			}
		}
		failDeletes(t, rig, func() { loop.intervals(t, 1) })
	}
	refusedElsewhere := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		reaping := newSweepRigVia(t, rig.url, rig.url, time.Hour, heldSweepClock())
		for _, sessionID := range []string{gone, back} {
			testwait.Until(t, "the reaping listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
				_, state := reaping.harness.sessions.Lookup(sessionID)
				return state, state == session.Live
			})
		}
		ended := make(chan string, 16)
		stop := rig.harness.sessions.OnChange(func(change session.Change) {
			if _, state := rig.harness.sessions.Lookup(change.SessionID); state == session.Gone {
				select {
				case ended <- change.SessionID:
				default:
				}
			}
		})
		defer stop()
		refused := func(string) error { return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied) }
		reaping.deps.consumers.consumers.SetInfoFault(refused)
		reaping.deps.consumers.consumers.SetDeleteSendFault(refused)
		reaping.now.advance(sweepLapse)
		reaped := reaping.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
			DeleteConsumer: func(ctx context.Context, sessionID string) {
				reaping.deps.consumers.deleteConsumer(ctx, reaping.deps, sessionID, nil)
			},
		})
		if reaped != 2 {
			t.Fatalf("the reaping listener deleted %d records, want both sessions'", reaped)
		}
		if !reaping.deps.consumers.grantRefused() {
			t.Fatal("the reaping listener's consumer delete started no refusal episode")
		}
		for seen := map[string]bool{}; !seen[gone] || !seen[back]; {
			seen[testwait.Receive(t, "the rig's copy to read the records of "+gone+" and "+back+" gone", ended)] = true
		}
	}
	for _, row := range []struct {
		name string
		edge bool
		fail func(t *testing.T, rig *sweepRig, loop *sweepLoop)
	}{
		{"the reaper's, on a shared listener", false, reaper},
		{"a clean stop's, on a shared listener", false, cleanStop},
		{"a sweep pass's, on a shared listener", false, sweepPass},
		{"the reaper's on another listener without the consumer grant, on a shared listener", false, refusedElsewhere},
		{"the reaper's, on an edge listener", true, reaper},
		{"a clean stop's, on an edge listener", true, cleanStop},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
			if row.edge {
				rig.sweep = newSessionConsumerSweep(testEdgeGrant(t, metrics.New()), rig.deps.consumers, rig.harness.sessions, rig.deps, &sessionRelays{}, rig.harness.config.logger)
			}
			wire := watchConsumerLists(t, testnats.Connect(t, url))
			rig.register(t, gone)
			rig.register(t, back)
			loop := rig.startLoop(t, newSweepLoopClock())

			row.fail(t, rig, loop)

			rig.requireConsumer(t, gone)
			rig.requireConsumer(t, back)
			floor := lastResumeRecord(t, rig.harness.client, gone)
			rig.register(t, back)
			before := wire.through(rig.deps.consumers, rig.inbox)
			loop.intervals(t, 1)

			if sent := wire.through(rig.deps.consumers, rig.inbox).since(before); sent.pages != 0 {
				t.Fatalf("the interval after the failed deletes sent %s, want none", sent)
			}
			rig.requireNoConsumer(t, gone)
			if after := lastResumeRecord(t, rig.harness.client, gone); after <= floor {
				t.Fatalf("the retry of %s's delete wrote no resume record (newest at sequence %d, %d before it)", gone, after, floor)
			}
			rig.requireConsumer(t, back)
		})
	}
}

func TestTheHolderRetriesAStandbysFailedDeleteAfterItsEmptyTermListBeforeItsLoopsStart(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holder := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	standby := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	standby.sweep.relays.owned.Store(false)
	relays := holder.startRelays(t, "sweep-holder-machine")
	loops := &holderLoops{deps: holder.deps, sweep: holder.sweep}
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	receiver := newDurableReceiver(durableReceiverOptions{
		client:                     holder.harness.client,
		consumer:                   bus.ListenerDurable("test-machine"),
		undecided:                  newUndecidedMessages(&firstReadiness{}),
		handle:                     func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() },
		relays:                     relays,
		observeSessionConsumerEnds: loops.observeSessionConsumerEnds,
		refused:                    func(err error) { t.Errorf("the holder refused its durable: %v", err) },
		logger:                     holder.harness.config.logger,
		timing:                     testReceiveTiming(),
	})
	startLoops := make(chan struct{})
	loopsReached := make(chan struct{})
	loopsStarted := make(chan struct{})
	clk := newSweepLoopClock()
	receiver.Start(func(ctx context.Context) []<-chan struct{} {
		close(loopsReached)
		select {
		case <-ctx.Done():
			return nil
		case <-startLoops:
		}
		done := startSessionConsumerSweep(ctx, clk, holder.deps.consumers, holder.deps, holder.sweep,
			defaultSessionConsumerSweepInterval, sweepPhase(holder.inbox, defaultSessionConsumerSweepInterval))
		close(loopsStarted)
		return []<-chan struct{}{done}
	})
	t.Cleanup(func() {
		select {
		case <-startLoops:
		default:
			close(startLoops)
		}
		receiver.Stop(testwait.Context(t))
	})
	testwait.Receive(t, "the receiver to reach its holder loops after beginning the term", loopsReached)
	holder.awaitTermList(t)
	holder.sweep.mu.Lock()
	listed := len(holder.sweep.termList)
	holder.sweep.mu.Unlock()
	if listed != 0 {
		t.Fatalf("the holder's completed term list holds %d session consumers, want none", listed)
	}
	if !holder.deps.consumers.consumerGrantHeld() {
		t.Fatal("the completed term list recorded no answered consumer call")
	}

	const gone, back = "ses_activation_retry_gone", "ses_activation_retry_back"
	ended := make(chan string, 16)
	t.Cleanup(holder.harness.sessions.OnChange(func(change session.Change) {
		if _, state := holder.harness.sessions.Lookup(change.SessionID); state == session.Gone {
			select {
			case ended <- change.SessionID:
			default:
			}
		}
	}))
	standby.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
		return errors.New("the standby's delete never reached the server")
	})
	defer standby.deps.consumers.consumers.SetDeleteSendFault(nil)
	for _, sessionID := range []string{gone, back} {
		standby.register(t, sessionID)
		testwait.Until(t, "the holder's copy to hold "+sessionID+" before its removal", func() (session.State, bool) {
			_, state := holder.harness.sessions.Lookup(sessionID)
			return state, state == session.Live
		})
		standby.deregister(t, sessionID, "")
		for testwait.Receive(t, "the holder's copy to observe "+sessionID+" removed", ended) != sessionID {
		}
		holder.requireConsumer(t, sessionID)
	}
	failed := &standby.deps.consumers.failed
	failed.mu.Lock()
	_, goneFailed := failed.ids[gone]
	_, backFailed := failed.ids[back]
	failed.mu.Unlock()
	if !goneFailed || !backFailed {
		t.Fatal("the standby did not retain both failed deletes")
	}
	if standby.sweep.relays.owned.Load() {
		t.Fatal("the listener whose deletes failed became the holder")
	}

	floor := lastResumeRecord(t, holder.harness.client, gone)
	standby.register(t, back)
	newer, err := holder.consumers.Info(testwait.Context(t), back)
	if err != nil {
		t.Fatalf("read the consumer of the newer registration: %v", err)
	}
	before := wire.through(holder.deps.consumers, holder.inbox)
	close(startLoops)
	testwait.Receive(t, "the holder's sweep loop to start after the failed deletes", loopsStarted)
	(&sweepLoop{clock: clk}).intervals(t, 1)

	if sent := wire.through(holder.deps.consumers, holder.inbox).since(before); sent.pages != 0 {
		t.Fatalf("the first holder pass after the failed deletes sent %s, want no lists", sent)
	}
	holder.requireNoConsumer(t, gone)
	if after := lastResumeRecord(t, holder.harness.client, gone); after <= floor {
		t.Fatalf("the holder wrote no new resume record for %s's deleted consumer: sequence %d, before %d", gone, after, floor)
	}
	kept, err := holder.consumers.Info(testwait.Context(t), back)
	if err != nil || kept == nil || !kept.Created.Equal(newer.Created) {
		t.Fatalf("the holder replaced the newer registration's consumer: before %+v, after %+v, error %v", newer, kept, err)
	}
}

func TestTheHolderStopsObservingSessionEndsWhenItsTermEnds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holder := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	writer := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	holder.register(t, "ses_hook_grant")
	loops := &holderLoops{deps: holder.deps, sweep: holder.sweep}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := loops.observeSessionConsumerEnds(ctx)
	defer stop()
	ended := make(chan string, 16)
	t.Cleanup(holder.harness.sessions.OnChange(func(change session.Change) {
		if _, state := holder.harness.sessions.Lookup(change.SessionID); state == session.Gone {
			select {
			case ended <- change.SessionID:
			default:
			}
		}
	}))
	remove := func(sessionID string) {
		t.Helper()
		writer.register(t, sessionID)
		testwait.Until(t, "the observing holder to read "+sessionID+" live", func() (session.State, bool) {
			_, state := holder.harness.sessions.Lookup(sessionID)
			return state, state == session.Live
		})
		if err := writer.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("remove %s's registration on another listener: %v", sessionID, err)
		}
		for testwait.Receive(t, "the observing holder to read "+sessionID+" removed", ended) != sessionID {
		}
	}
	remove("ses_hook_active")
	holder.deps.consumers.retryFailedDeletes(testwait.Context(t), holder.deps)
	holder.requireNoConsumer(t, "ses_hook_active")

	stop()
	stop()
	remove("ses_hook_stopped")
	holder.deps.consumers.retryFailedDeletes(testwait.Context(t), holder.deps)
	holder.requireConsumer(t, "ses_hook_stopped")
}

func TestAFailedReceiveBeginRemovesItsSessionEndHooks(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holder := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	writer := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	holder.register(t, "ses_failed_begin_grant")
	loops := &holderLoops{deps: holder.deps, sweep: holder.sweep}
	receiver := newDurableReceiver(durableReceiverOptions{
		client:                     holder.harness.client,
		observeSessionConsumerEnds: loops.observeSessionConsumerEnds,
		undecided:                  newUndecidedMessages(&firstReadiness{}),
		logger:                     holder.harness.config.logger,
		timing:                     testReceiveTiming(),
	})
	if err := receiver.begin(testwait.Context(t), receiver.consumer, "invalid..delivery", 0, 0, nil); err == nil {
		t.Fatal("a receive begin on an invalid subject succeeded")
	}
	const sessionID = "ses_failed_begin_deleted"
	ended := make(chan struct{}, 1)
	t.Cleanup(holder.harness.sessions.OnChange(func(change session.Change) {
		if change.SessionID == sessionID {
			if _, state := holder.harness.sessions.Lookup(sessionID); state == session.Gone {
				select {
				case ended <- struct{}{}:
				default:
				}
			}
		}
	}))
	writer.register(t, sessionID)
	testwait.Until(t, "the failed beginner's copy to read the later registration", func() (session.State, bool) {
		_, state := holder.harness.sessions.Lookup(sessionID)
		return state, state == session.Live
	})
	if err := writer.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("delete the later registration: %v", err)
	}
	testwait.Receive(t, "the failed beginner's copy to read the later removal", ended)
	holder.deps.consumers.retryFailedDeletes(testwait.Context(t), holder.deps)
	holder.requireConsumer(t, sessionID)
}

func TestAListenerThatNeverHeldTheConsumerGrantKeepsNoObservedDelete(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	registering := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	observing := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	episodes := clocktest.New(time.Now())
	observing.deps.consumers.now = episodes.Now
	var calls atomic.Int32
	refused := func(string) error {
		calls.Add(1)
		return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied)
	}
	observing.deps.consumers.consumers.SetInfoFault(refused)
	observing.deps.consumers.consumers.SetDeleteSendFault(refused)
	t.Cleanup(observing.harness.sessions.OnDelete(observing.deps.consumers.keepObserved))
	ended := make(chan string, 16)
	t.Cleanup(observing.harness.sessions.OnChange(func(change session.Change) {
		if _, state := observing.harness.sessions.Lookup(change.SessionID); state == session.Gone {
			select {
			case ended <- change.SessionID:
			default:
			}
		}
	}))
	const before, during, after = "ses_sweep_no_grant_before", "ses_sweep_no_grant_during", "ses_sweep_no_grant_after"
	for _, sessionID := range []string{before, during, after} {
		registering.register(t, sessionID)
		testwait.Until(t, "the observing listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
			_, state := observing.harness.sessions.Lookup(sessionID)
			return state, state == session.Live
		})
	}
	if observing.deps.consumers.consumerGrantHeld() {
		t.Fatal("precondition: the server answered a session consumer call of the observing listener")
	}
	observing.deregister(t, "ses.no.consumer", "")
	if made := calls.Load(); made != 0 {
		t.Fatalf("the cleanup of a session that names no consumer made %d consumer calls, want none", made)
	}
	if observing.deps.consumers.consumerGrantHeld() {
		t.Fatal("the cleanup that made no consumer call recorded the session-consumer grant as held")
	}
	observe := func(sessionID string) {
		t.Helper()
		if err := registering.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("delete %s's record: %v", sessionID, err)
		}
		for {
			if testwait.Receive(t, "the observing listener's copy to read "+sessionID+" gone", ended) == sessionID {
				return
			}
		}
	}
	kept := func() []string {
		failed := &observing.deps.consumers.failed
		failed.mu.Lock()
		defer failed.mu.Unlock()
		var names []string
		for sessionID := range failed.ids {
			names = append(names, sessionID)
		}
		return names
	}

	observe(before)
	observing.deps.consumers.grantRefusal("delete a session consumer", "", bus.ErrPublishDenied)
	observe(during)
	episodes.Advance(noGrantBackoff)
	if observing.deps.consumers.grantRefused() {
		t.Fatal("the refusal episode stands past noGrantBackoff")
	}
	observe(after)

	if names := kept(); len(names) != 0 {
		t.Fatalf("the listener that never held the grant kept %v for its retry by name, want none", names)
	}
	observing.deps.consumers.retryFailedDeletes(testwait.Context(t), observing.deps)
	if made := calls.Load(); made != 0 {
		t.Fatalf("the retry by name of the listener that never held the grant made %d consumer calls, want none", made)
	}

	observing.deps.consumers.consumers.SetInfoFault(nil)
	observing.deps.consumers.consumers.SetDeleteSendFault(nil)
	const control = "ses_sweep_no_grant_control"
	observing.register(t, control)
	testwait.Until(t, "the registering listener's copy to hold the record of "+control, func() (session.State, bool) {
		_, state := registering.harness.sessions.Lookup(control)
		return state, state == session.Live
	})
	observe(control)
	if names := kept(); !slices.Equal(names, []string{control}) {
		t.Fatalf("once the server answered a session consumer call of its own, the listener kept %v for its retry by name, want %s", names, control)
	}
}

func TestAnEdgeListenerRunsNoSweepPass(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	rig.sweep = newSessionConsumerSweep(testEdgeGrant(t, metrics.New()), rig.deps.consumers, rig.harness.sessions, rig.deps, &sessionRelays{}, rig.harness.config.logger)
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	const ended = "ses_sweep_edge_ended"
	rig.register(t, ended)
	if err := rig.harness.sessions.Delete(testwait.Context(t), ended); err != nil {
		t.Fatalf("delete %s's record: %v", ended, err)
	}
	loop := rig.startLoop(t, newSweepLoopClock())
	before := wire.through(rig.deps.consumers, rig.inbox)

	loop.intervals(t, 10)

	if sent := wire.through(rig.deps.consumers, rig.inbox).since(before); sent.pages != 0 {
		t.Fatalf("an edge listener sent %s over ten intervals, want none", sent)
	}
	rig.requireConsumer(t, ended)
}

func checkSweepRefillRecovery(t *testing.T) {
	t.Helper()
	t.Parallel()
	for _, missing := range []bool{true, false} {
		name := "a record missing without a marker"
		if !missing {
			name = "an unchanged refill"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
			watchClock := clocktest.New(time.Now())
			replaceWatcher(t, rig.harness.sessions, "watcher", "session registry", unwrappedKV,
				kvwatch.WithNow(watchClock.Now), kvwatch.WithRequestWait(untilGiveUp(t)))
			testwait.Eventually(t, "the session copy's initial read to complete", func() bool {
				return rig.harness.sessions.Servable() == nil
			})
			wire := watchConsumerLists(t, testnats.Connect(t, url))
			const ended, live = "ses_sweep_refill_missing", "ses_sweep_refill_live"
			rig.store(t, contracts.LegacyAgentSubject("ses_sweep_refill_bystander"))
			rig.register(t, ended)
			rig.register(t, live)
			start := rig.startSeq(t, ended)
			if start <= 1 {
				t.Fatalf("the consumer starts at %d, want a nonzero floor before its start", start)
			}
			loop := rig.startLoop(t, newSweepLoopClock())
			loop.intervals(t, 2)
			settled := wire.through(rig.deps.consumers, rig.inbox)
			if settled.lists != 1 || settled.pages != 1 {
				t.Fatalf("the first two intervals sent %s, want the first pass's one list", settled)
			}
			var lapses atomic.Int32
			t.Cleanup(rig.harness.sessions.OnLapse(func(string) { lapses.Add(1) }))
			floorBefore := lastResumeRecord(t, rig.harness.client, ended)

			rig.harness.sessions.Disconnected()
			watchClock.Advance(3 * time.Minute)
			if rig.harness.sessions.Servable() == nil {
				t.Fatal("the disconnected copy is still servable past its stale bound")
			}
			if missing {
				if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, ended)}); err != nil {
					t.Fatalf("remove %s's record without a marker: %v", ended, err)
				}
			}
			if err := rig.harness.sessions.Rewatch(testwait.Context(t), rig.harness.client.Conn); err != nil {
				t.Fatalf("refill the session copy: %v", err)
			}
			testwait.Eventually(t, "the refill to complete before the next sweep interval", func() bool {
				return rig.harness.sessions.Servable() == nil
			})
			if !rig.sweep.trusted() {
				t.Fatal("the completed refill left the next sweep untrusted")
			}
			wantLists := 0
			if missing {
				wantLists = 1
				rig.requireState(t, ended, session.Gone)
			} else {
				rig.requireState(t, ended, session.Live)
			}
			if got := lapses.Load(); got != int32(wantLists) {
				t.Fatalf("the completed refill reported %d lapses, want %d", got, wantLists)
			}
			if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != 0 {
				t.Fatalf("the refill sent %s before an interval, want none", sent)
			}

			loop.intervals(t, 1)

			if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.lists != wantLists || sent.pages != wantLists {
				t.Fatalf("the trusted pass after the refill sent %s, want %d lists", sent, wantLists)
			}
			if missing {
				rig.requireNoConsumer(t, ended)
				if after := lastResumeRecord(t, rig.harness.client, ended); after <= floorBefore {
					t.Fatalf("the sweep wrote no new resume record: newest at %d, %d before it", after, floorBefore)
				}
				if floor, err := resumeRecordFloor(rig.harness.client, ended); err != nil || floor != start-1 {
					t.Fatalf("the sweep's resume floor = %d, %v; want %d, the sequence before the consumer's start", floor, err, start-1)
				}
			} else {
				rig.requireConsumer(t, ended)
				if after := lastResumeRecord(t, rig.harness.client, ended); after != floorBefore {
					t.Fatalf("an unchanged refill wrote a resume record at %d, want unchanged at %d", after, floorBefore)
				}
			}
			rig.requireConsumer(t, live)
			loop.intervals(t, 1)
			if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != wantLists {
				t.Fatalf("the following interval sent more lists: %s, want %d requests in all", sent, wantLists)
			}
		})
	}
}

func checkSweepFromNoCause(t *testing.T) {
	t.Helper()
	t.Parallel()
	for _, refused := range []bool{false, true} {
		name := "an untrusted session copy"
		if refused {
			name = "a grant refusal alone"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
			wire := watchConsumerLists(t, testnats.Connect(t, url))
			const ended = "ses_sweep_settled_then_untrusted"
			rig.register(t, ended)
			clk := newSweepLoopClock()
			rig.deps.consumers.now = clk.Now
			loop := rig.startLoop(t, clk)
			loop.intervals(t, 2)
			settled := wire.through(rig.deps.consumers, rig.inbox)
			rig.sweep.mu.Lock()
			pending, held := rig.sweep.pendingLocked(), rig.sweep.termList != nil
			rig.sweep.mu.Unlock()
			if settled.lists != 1 || pending || held {
				t.Fatalf("precondition: lists %s, pending %v, term list held %v; want one list and no cause or term list", settled, pending, held)
			}
			if err := rig.harness.sessions.Delete(testwait.Context(t), ended); err != nil {
				t.Fatalf("delete %s's record: %v", ended, err)
			}
			trusted := rig.sweep.sessions
			if refused {
				rig.deps.consumers.grantRefusal("list session consumers", "", bus.ErrPublishDenied)
			} else {
				rig.sweep.sessions = coldSessions{trusted}
			}

			loop.intervals(t, 1)

			if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.pages != 0 {
				t.Fatalf("the skipped pass sent %s, want none", sent)
			}
			rig.requireConsumer(t, ended)
			rig.sweep.sessions = trusted
			loop.intervals(t, 2)
			wantLists := 1
			if refused {
				wantLists = 0
				rig.requireConsumer(t, ended)
			} else {
				rig.requireNoConsumer(t, ended)
			}
			if sent := wire.through(rig.deps.consumers, rig.inbox).since(settled); sent.lists != wantLists || sent.pages != wantLists {
				t.Fatalf("the following intervals sent %s, want %d lists in all", sent, wantLists)
			}
		})
	}
}

func TestTheSweepDeletesTheConsumerOfASessionThatAListenerWithoutTheGrantReaped(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	shared := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	reaping := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	const ended = "ses_sweep_reaped_without_the_grant"
	shared.register(t, ended)
	loop := shared.startLoop(t, newSweepLoopClock())
	loop.intervals(t, 2)
	testwait.Until(t, "the reaping listener's copy to hold the record of "+ended, func() (session.State, bool) {
		_, state := reaping.harness.sessions.Lookup(ended)
		return state, state == session.Live
	})
	refused := func(string) error { return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied) }
	reaping.deps.consumers.consumers.SetInfoFault(refused)
	reaping.deps.consumers.consumers.SetDeleteSendFault(refused)
	reaping.now.advance(sweepLapse)

	reaped := reaping.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		DeleteConsumer: func(ctx context.Context, sessionID string) {
			reaping.deps.consumers.deleteConsumer(ctx, reaping.deps, sessionID, nil)
		},
	})

	if reaped != 1 {
		t.Fatalf("the reaping listener deleted %d records, want %s's", reaped, ended)
	}
	if !reaping.deps.consumers.grantRefused() {
		t.Fatal("the reaping listener's consumer delete started no refusal episode")
	}
	testwait.Until(t, "the shared listener's copy to read "+ended+" gone", func() (session.State, bool) {
		_, state := shared.harness.sessions.Lookup(ended)
		return state, state == session.Gone
	})
	shared.requireConsumer(t, ended)
	floor := lastResumeRecord(t, shared.harness.client, ended)

	loop.intervals(t, 2)

	shared.requireNoConsumer(t, ended)
	if after := lastResumeRecord(t, shared.harness.client, ended); after <= floor {
		t.Fatalf("no resume record of %s was written by the delete of its consumer (newest at sequence %d, %d before it)", ended, after, floor)
	}
}

func TestASecondListenersDeleteLeavesARestartedSessionTheMessagesItAskedForAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		behind, sameStart bool
	}{
		{"every copy of the session bucket is current", false, false},
		{"the copy that the second listener reads still holds the record from before the stop", true, false},
		{"the session asks for all that its first consumer had, so both consumers have one start", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkSecondListenersDelete(t, row.behind, row.sameStart)
		})
	}
}

type copyBehindKV struct {
	natsgo.KeyValue
	held atomic.Pointer[natsgo.KeyValueEntry]
}

func (kv *copyBehindKV) wrap(old bus.KeyValue) bus.KeyValue {
	kv.KeyValue = old.Legacy()
	return bus.NewKeyValue(kv, old.WatchHandle(), old.Streams())
}

func (kv *copyBehindKV) stopAt(t *testing.T, key string) {
	t.Helper()
	entry, err := kv.KeyValue.Get(key)
	if err != nil {
		t.Fatalf("read the record of %s that the copy stops at: %v", key, err)
	}
	kv.held.Store(&entry)
}

func (kv *copyBehindKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if held := kv.held.Load(); held != nil && (*held).Key() == key {
		return *held, nil
	}
	return kv.KeyValue.Get(key)
}

func checkSecondListenersDelete(t *testing.T, behind, sameStart bool) {
	const sessionID = "ses_sweep_two_deletes"
	url := testnats.URL(t)
	name, _ := bus.SessionConsumerName(sessionID)
	calls := clocktest.New(time.Now())
	listener := func(options ...session.SessionRegistryOption) (*sweepRig, *testnats.UnansweredRelay, func()) {
		link := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+name)
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(client.Close)
		now := heldSweepClock()
		rig := sweepOver(newSessionConsumerRigWithConnectionsAt(t, client, url, link.URL(), nil,
			[]bus.ConnectOption{bus.WithClock(calls)}, now.Now, append(sweepSessionOptions(time.Hour), options...)...), now)
		rig.deps.clock, rig.deps.consumers.clock = calls, calls
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		link.HoldNext(held)
		return rig, link, release
	}
	stopping, stoppingLink, releaseStopping := listener()
	bucket := &copyBehindKV{}
	other, otherLink, releaseOther := listener(session.WithSessionBucketWrap(bucket.wrap))
	other.register(t, "ses_sweep_two_deletes_elsewhere")
	loop := other.startLoop(t, newSweepLoopClock())
	t.Cleanup(releaseOther)
	loop.intervals(t, 1)

	stopping.store(t, contracts.LegacyAgentSubject("ses_sweep_two_deletes_elsewhere"))
	stopping.register(t, sessionID)
	taken, asksFor := stopping.startSeq(t, sessionID), uint64(2)
	testwait.Until(t, "the other listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
		_, state := other.harness.sessions.Lookup(sessionID)
		return state, state == session.Live
	})
	agent := contracts.LegacyAgentSubject(sessionID)
	last := uint64(0)
	for range 4 {
		last = stopping.store(t, agent)
	}
	stopping.settle(t, sessionID, 4)
	if sameStart {
		asksFor = 4
	}
	from := last + 1 - asksFor
	if sameStart && from != taken {
		t.Fatalf("the session asks for all from %d again, and its first consumer started at %d", from, taken)
	}

	if behind {
		bucket.stopAt(t, sessionID)
	}
	stopping.deregisterWithoutWaiting(t, sessionID, "")
	testwait.Until(t, "the stopping listener to send its delete", func() (int, bool) {
		sent := stoppingLink.Sent()
		return sent, sent == 1
	})
	testwait.Eventually(t, "the other listener to keep the name of "+sessionID+" for a delete", func() bool {
		failed := &other.deps.consumers.failed
		failed.mu.Lock()
		defer failed.mu.Unlock()
		_, kept := failed.ids[sessionID]
		return kept
	})
	loop.clock.Set(loop.clock.AwaitArmed(t, "the other listener's sweep to wait for its next instant", 1)[0])
	testwait.Until(t, "the other listener to send its delete", func() (int, bool) {
		sent := otherLink.Sent()
		return sent, sent == 1
	})
	releaseStopping()
	awaitConsumerDeletes(t, stopping.deps.consumers, "the session restarts")
	stopping.requireNoConsumer(t, sessionID)

	stopping.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", stopping.streamID(t), from-1))
	if start := stopping.startSeq(t, sessionID); start != from {
		t.Fatalf("the restarted session's consumer starts at %d, want %d, the sequence after its resume point", start, from)
	}
	releaseOther()
	loop.clock.AwaitArmed(t, "the other listener's sweep to end its pass", 1)

	if start := stopping.startSeq(t, sessionID); start != from {
		t.Fatalf("after the other listener's delete the consumer starts at %d, want %d: the session asked for %d to %d again and gets none of them", start, from, from, last)
	}
	stopping.awaitPending(t, sessionID, asksFor)
}

type heldLive struct {
	sweptSessions
	sessionID string
	held      *atomic.Bool
}

func (s heldLive) Lookup(sessionID string) (session.SessionEntry, session.State) {
	entry, state := s.sweptSessions.Lookup(sessionID)
	if sessionID == s.sessionID && s.held.Load() {
		return entry, session.Live
	}
	return entry, state
}

func (rig *sessionConsumerRig) dropRecord(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, sessionID)}); err != nil {
		t.Fatalf("remove the record of %s from the bucket: %v", sessionID, err)
	}
}

func (rig *sweepRig) lapse(t *testing.T, sessionID string) {
	t.Helper()
	rig.dropRecord(t, sessionID)
	t.Cleanup(rig.harness.sessions.OnLapse(rig.sweep.lapsed))
	armed := rig.sweepArms()
	rig.now.advance(sweepLapse)
	rig.harness.sessions.PruneLapsed()
	testwait.Eventually(t, "the sweep to hear the lapse of "+sessionID, func() bool { return rig.sweepArms() > armed })
}

func (rig *sweepRig) sweepArms() uint64 {
	rig.sweep.mu.Lock()
	defer rig.sweep.mu.Unlock()
	return rig.sweep.arms
}

func requireLapsedLines(t *testing.T, lines *eventlinetest.Lines, sessionID, what string, want int) {
	t.Helper()
	if got := lines.SessionEnds(t, sessionID)[eventline.SessionEndLapsed]; got != want {
		t.Fatalf("%s the Log holds %d lapsed end lines of %s, want %d", what, got, sessionID, want)
	}
}

// A session whose record lapsed with no delete has its lapsed end line written once, by the delete
// of its consumer that the server accepts, which reads the session's key with no message at all:
// the sweep pass's, or the retry's by name after the pass's delete failed, or, once the retry
// failed too, the pass's that lists the consumer in the retry's interval; a pass of a listener
// that started after the lapse and so never heard it; and the session's own stop, which ends no
// registration since its record is gone, and so writes no clean_stop. A second delete of the same
// consumer writes none, and so do the passes that run while the accepted delete's answer is held.
// A delete that wrote the line and then failed, as a fresh-mode delete whose selection clear the
// bucket refused does, leaves the delete of the consumer a later registration of the session made
// to the marker that registration's stop left, which writes none. A lapse the sweep hears while a
// pass runs arms the next pass, whose delete writes the line; so does a lapse that a pass over a
// copy not to be trusted passed over.
// A record a stop or the reaper deleted leaves a marker, so the consumer delete that follows it
// writes no lapsed line beside that end's own, whichever listener's it is: another listener's pass
// or the retry after the stop's own delete failed, or this listener's delete after the session
// registered again here and stopped.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALapsedSessionsEndLineIsWrittenOnceByTheDeleteThatTakesItsConsumer(t *testing.T) {
	newRig := func(t *testing.T) (*sweepRig, *eventlinetest.Lines) {
		t.Helper()
		lines := eventlinetest.Install(t, eventline.Listener, "sweep-lapses", time.Hour)
		url := testnats.URL(t)
		return newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock()), lines
	}
	t.Run("a lapse whose delete lands, and a second delete", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_lands"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the pass deleted the consumer", 1)
		rig.sweep.lapsed(lapsing)
		if got := rig.deps.consumers.tryDelete(ctx, rig.deps, lapsing, nil); got != consumerDeleted {
			t.Fatalf("the second delete of the consumer of %s came to %d, want it found gone", lapsing, got)
		}
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after a second delete and a pass", 1)
	})
	t.Run("a failed delete retried by name", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_retried"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.sweep.pass(ctx)
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "after the pass whose delete failed", 0)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the retry by name deleted the consumer", 1)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after another retry and a pass", 1)
	})
	t.Run("two failed deletes, then the pass in the second's interval", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing, other = "ses_sweep_lapse_failed_twice", "ses_sweep_lapse_other"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		var deletes atomic.Int32
		rig.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
			if deletes.Add(1) > 2 {
				return nil
			}
			return errors.New("the delete never reached the server")
		})
		rig.sweep.pass(ctx)
		rig.requireConsumer(t, lapsing)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.requireConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "after the pass's and the retry's failed deletes", 0)
		rig.sweep.lapsed(other)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the second pass deleted the consumer", 1)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after another retry and a pass", 1)
	})
	t.Run("a delete that failed after its line", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Listener, "sweep-lapses", time.Hour)
		uri, admin := selectionHub(t)
		client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		rig := newSessionConsumerRigOn(t, client, uri)
		freezeRegistrationBudgets(rig.deps)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_clear_refused"
		rig.subscribe(t, consumerRegistration(lapsing, "epoch-1"))
		current, _ := freshSessionRecord(t, admin, lapsing)
		rig.dropRecord(t, lapsing)
		js, err := admin.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		selection, err := js.StreamInfo("KV_"+consumernames.SessionBucket, natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		consumers := rig.deps.consumers
		consumers.consumers.SetDeleteAnswerFault(func(name string) error {
			if name != current.Current {
				return nil
			}
			refusing := selection.Config
			refusing.MaxMsgSize = 1
			_, err := js.UpdateStream(&refusing, natsgo.Context(ctx))
			return err
		})
		if got := consumers.tryDelete(ctx, rig.deps, lapsing, nil); got != consumerFailed {
			t.Fatalf("the delete of %s whose clear the bucket refused came to %d, want it failed", lapsing, got)
		}
		requireLapsedLines(t, lines, lapsing, "once the delete took the consumer and its clear was refused", 1)
		consumers.consumers.SetDeleteAnswerFault(nil)
		if _, err := js.UpdateStream(&selection.Config, natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
		rig.subscribe(t, consumerRegistration(lapsing, "epoch-2"))
		if held := consumersOf(t, admin, lapsing); len(held) != 1 {
			t.Fatalf("UNKNOWN: after its registration again the stream holds %v of %s, want its one new current", held, lapsing)
		}
		if err := rig.harness.sessions.Delete(ctx, lapsing); err != nil {
			t.Fatal(err)
		}
		consumers.deleteConsumer(ctx, rig.deps, lapsing, nil)
		if held := consumersOf(t, admin, lapsing); len(held) != 0 {
			t.Fatalf("UNKNOWN: after the delete of its new current the stream holds %v of %s, want none", held, lapsing)
		}
		requireLapsedLines(t, lines, lapsing, "once the delete of the session's new current landed", 1)
	})
	t.Run("a lapse heard while a pass runs", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const during, before = "ses_sweep_lapse_during", "ses_sweep_lapse_before"
		rig.register(t, during)
		rig.register(t, before)
		rig.dropRecord(t, during)
		rig.dropRecord(t, before)
		rig.now.advance(sweepLapse)
		held := &atomic.Bool{}
		held.Store(true)
		rig.sweep.sessions = heldLive{sweptSessions: rig.harness.sessions, sessionID: during, held: held}
		rig.sweep.lapsed(before)
		rig.deps.consumers.beforeConsumerDelete = func(sessionID string) {
			if sessionID == before {
				rig.sweep.lapsed(during)
			}
		}
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, before)
		rig.requireConsumer(t, during)
		requireLapsedLines(t, lines, before, "once the pass deleted the consumer", 1)
		requireLapsedLines(t, lines, during, "after the pass that heard the lapse", 0)
		held.Store(false)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, during)
		requireLapsedLines(t, lines, during, "once the next pass deleted the consumer", 1)
	})
	t.Run("a lapse a pass over a cold copy passed over", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_cold"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.sweep.sessions = coldSessions{rig.harness.sessions}
		rig.sweep.pass(ctx)
		rig.requireConsumer(t, lapsing)
		rig.sweep.sessions = rig.harness.sessions
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the trusted pass deleted the consumer", 1)
	})
	t.Run("a stop a listener serves after the lapse", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_stopped"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.deregister(t, lapsing, "")
		rig.requireNoConsumer(t, lapsing)
		lapsed := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}
		lines.RequireSessionEnds(t, lapsing, "once the stop's delete took the consumer", lapsed)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after a retry and a pass", lapsed)
	})
	t.Run("a lapse another listener's pass took, then a later registration's stop here", func(t *testing.T) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_registered_again"
		rig.register(t, lapsing)
		testwait.Until(t, "the other listener's copy to hold the record of "+lapsing, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(lapsing)
			return state, state == session.Live
		})
		rig.lapse(t, lapsing)
		other.lapse(t, lapsing)
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.sweep.pass(ctx)
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, lapsing)
		other.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		lines.RequireSessionEnds(t, lapsing, "once the other listener's pass took the consumer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
		rig.register(t, lapsing)
		rig.deregister(t, lapsing, "")
		rig.requireNoConsumer(t, lapsing)
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1, eventline.SessionEndCleanStop: 1}
		lines.RequireSessionEnds(t, lapsing, "once the later registration's stop took its consumer", ended)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after a retry and a pass", ended)
	})
	t.Run("a listener that started after the lapse", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_restarted"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		started := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		testwait.Eventually(t, "the started listener's copy to finish its first read", started.harness.sessions.CacheReady)
		started.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		lapsed := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}
		lines.RequireSessionEnds(t, lapsing, "once the started listener's pass took the consumer", lapsed)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after the pass of the listener that heard the lapse", lapsed)
	})
	t.Run("passes that run while a stop's accepted delete has no answer yet", func(t *testing.T) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_answer_held"
		rig.register(t, lapsing)
		testwait.Until(t, "the other listener's copy to hold the record of "+lapsing, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(lapsing)
			return state, state == session.Live
		})
		rig.lapse(t, lapsing)
		other.lapse(t, lapsing)
		var passed atomic.Bool
		rig.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
			rig.sweep.pass(ctx)
			other.sweep.pass(ctx)
			passed.Store(true)
			return nil
		})
		rig.deregister(t, lapsing, "")
		rig.deps.consumers.consumers.SetDeleteAnswerFault(nil)
		if !passed.Load() {
			t.Fatal("UNKNOWN: no pass ran while the stop's delete held its answer")
		}
		rig.requireNoConsumer(t, lapsing)
		lines.RequireSessionEnds(t, lapsing, "once the stop's delete had its answer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
	})
	stoppedRecord := func(t *testing.T, take func(ctx context.Context, rig, other *sweepRig)) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const stopped = "ses_sweep_stopped_failed_delete"
		rig.register(t, stopped)
		testwait.Until(t, "the other listener's copy to hold the record of "+stopped, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(stopped)
			return state, state == session.Live
		})
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.deregister(t, stopped, "")
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, stopped)
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndCleanStop: 1}
		lines.RequireSessionEnds(t, stopped, "once the stop deleted the record", ended)
		testwait.Until(t, "the other listener's copy to read "+stopped+" gone", func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(stopped)
			return state, state == session.Gone
		})
		take(ctx, rig, other)
		rig.requireNoConsumer(t, stopped)
		lines.RequireSessionEnds(t, stopped, "once a later delete took the consumer", ended)
	}
	t.Run("a stopped record whose consumer another listener's pass takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, _, other *sweepRig) { other.sweep.pass(ctx) })
	})
	t.Run("a stopped record whose consumer the retry takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, rig, _ *sweepRig) { rig.deps.consumers.retryFailedDeletes(ctx, rig.deps) })
	})
}
