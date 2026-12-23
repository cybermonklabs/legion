package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	// sweepSessionWindow is both windows the rig's registry judges a record's age by, so a
	// record twice this old reads gone (session.StateOf).
	sweepSessionWindow = time.Minute
	// sweepRecordTTL is the maximum age the rig's session bucket carries, which is also what the
	// registry answers a record past as absent (session.SessionRegistry.Get). The sweep confirms
	// every judgement against the bucket (session.SessionRegistry.Refresh), so a session reads
	// gone to the pass only once its record is past this too, as a deployed listener's is: the
	// bucket drops the record of a session that stopped heartbeating.
	sweepRecordTTL = time.Minute
	// sweepLapse is how far a test moves the clock to end a session: past both windows and past
	// the record's own age, with no wait of the clock's own.
	sweepLapse = 10 * time.Minute
)

// sweepRig is a session-consumer rig whose registry crosses the session windows on a clock the
// test moves (stateClock, session_state_test.go), and the sweep over it. A row runs a pass itself
// (sweep.pass), or starts the sweep's loop on a fake clock of its own (startLoop) and moves that
// clock through the loop's instants: no row waits on the real clock for an interval.
type sweepRig struct {
	*sessionConsumerRig
	sweep *sessionConsumerSweep
	now   *stateClock
	// url is the server's, which the rig's listener and its view of the consumers reach; inbox is
	// the inbox prefix of the rig's session-consumer connection (bus.WithInboxPrefix), by which
	// the wire attributes each consumer list to it (listWire).
	url   string
	inbox string
}

func newSweepRig(t *testing.T) *sweepRig { return newSweepRigKeeping(t, sweepRecordTTL) }

// newSweepRigKeeping is newSweepRig whose session bucket keeps a record for ttl, so a test can
// put the pass in front of a session its copy reads gone whose record the bucket still holds.
func newSweepRigKeeping(t *testing.T, ttl time.Duration) *sweepRig {
	t.Helper()
	url := testnats.URL(t)
	return newSweepRigVia(t, url, url, ttl, &stateClock{})
}

// newSweepRigVia is newSweepRigKeeping on the server at url, whose session-consumer connection
// goes to deliveryURL instead, a relay of url a row counts or drops that connection's requests
// through (testnats.UnansweredRelay), and whose registry reads now (heldSweepClock, or a zero
// stateClock, the wall clock moved on by what the row advanced). credentials are every
// connection's, for a server whose users are granted.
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

// sweepSessionOptions are the session registry's options of a sweep rig whose bucket keeps a
// record for ttl. The rig's clock goes to both of its registries apart from these
// (newSessionConsumerRigAt).
func sweepSessionOptions(ttl time.Duration) []session.SessionRegistryOption {
	return []session.SessionRegistryOption{
		session.WithSessionTTL(ttl),
		session.WithSessionLiveWindow(sweepSessionWindow),
		session.WithSessionGoneHorizon(sweepSessionWindow),
	}
}

// sweepOver is the sweep over rig, on the clock now that rig's registry was opened with. It
// names no url or inbox: newSweepRigVia sets both for the rows that read the wire by them.
func sweepOver(rig *sessionConsumerRig, now *stateClock) *sweepRig {
	// A pass runs only on the task holding its machine's durable binding (sessionRelays.owned).
	// The rig starts no relay - nothing here pulls a consumer - so the binding is held on a relay
	// set of its own, which the pass reads and nothing else touches; a row that needs the relays'
	// own list of the binding starts them (startRelays).
	relays := &sessionRelays{}
	relays.owned.Store(true)
	return &sweepRig{
		sessionConsumerRig: rig,
		sweep:              newSessionConsumerSweep(nil, rig.deps.consumers, rig.harness.sessions, rig.deps, relays, rig.harness.config.logger),
		now:                now,
	}
}

// register registers sessionID through the rig's routes, asking for the session consumer this
// sweep is about, and fails the test unless the stream holds it.
func (rig *sweepRig) register(t *testing.T, sessionID string) {
	t.Helper()
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.requireConsumer(t, sessionID)
}

// requireState fails the test unless the registry puts sessionID in want, so a row that proves
// nothing about the sweep - a session the clock did not end, say - fails where it went wrong
// rather than where the consumer was counted.
func (rig *sweepRig) requireState(t *testing.T, sessionID string, want session.State) {
	t.Helper()
	if _, state := rig.harness.sessions.Lookup(sessionID); state != want {
		t.Fatalf("the registry reads %s as %s, want %s", sessionID, state, want)
	}
}

// coldSessions is the session registry as a listener reads it while its copy of the session
// bucket has not been read: every answer is the real registry's but the cache, which is not
// ready. A registry's readiness is released once and never taken back
// (kvwatch.Watcher.Ready), so this is the only way to put a pass in front of a cold copy.
type coldSessions struct{ sweptSessions }

func (coldSessions) CacheReady() bool { return false }

// A session that ended without deregistering - its pane closed, its box gone, its listener
// killed - leaves its consumer holding a slot of the stream's consumer cap, which nothing but
// the server's inactivity threshold used to free. One pass after the registry reads it gone, the
// sweep deletes it.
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

// A session that is still registering keeps its consumer: that consumer is what delivers its
// stored messages, and a sweep that took it would leave the session reading nothing until its
// next registration created it again.
func TestTheSweepKeepsTheConsumerOfALiveSession(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_live"
	rig.register(t, sessionID)
	rig.requireState(t, sessionID, session.Live)

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

// The pass judges the session registry's record, not this listener's ownership of the session:
// a record naming another machine is another listener's to relay, and its session is as alive as
// any other, so its consumer stays. The sweep deletes only where the shared bucket holds no
// record at all, which is why a listener may delete a consumer it never created.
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

// A task that does not hold its machine's durable binding serves no session consumer of that
// machine (sessionRelays.owned, the same binding the relays follow), so it sweeps none: its
// pass does nothing, however plainly its copy of the bucket says the session has ended. Every
// other row of this file holds the binding, so without this one the whole cmd/listener suite
// passes with that gate taken out of sessionConsumerSweep.trusted (measured at 726f91df8).
func TestTheSweepDeletesNothingWhileAnotherTaskHoldsTheDurableBinding(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t)
	const sessionID = "ses_sweep_unbound_task"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)
	// A relay set whose binding this task does not hold: owned is false, as it is on the task
	// of a machine whose other task took the binding.
	rig.sweep.relays = &sessionRelays{}

	rig.sweep.pass(context.Background())

	rig.requireConsumer(t, sessionID)
}

// A listener whose copy of the session bucket has not been read yet would find every session of
// the fleet gone and delete every consumer on the stream. A pass over such a copy deletes
// nothing, however plainly the copy says the session has ended.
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

// The copy the pass judges a session by trails the bucket, so a session this listener has not
// caught up with reads gone here while the bucket still holds its registration. The pass
// confirms every judgement against the bucket itself, with the leader of that bucket's stream
// answering (session.SessionRegistry.RefreshFromLeader), and deletes nothing on a record the
// bucket answers, so a session another listener registered keeps the consumer that delivers
// its messages.
func TestTheSweepKeepsTheConsumerOfASessionTheBucketStillHolds(t *testing.T) {
	t.Parallel()
	// The bucket keeps its records for an hour, past the lapse below, so the record stands while
	// the windows the registry judges age by have long passed.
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

// heldSweepClock is a registry clock that stands at the moment it was made until a row advances
// it (stateClock): no session the row registered reads unresponsive or gone, and no record of it
// lapses in the cache, however long a loaded machine takes, so every cause a row's sweep meets is
// one the row made.
func heldSweepClock() *stateClock { return &stateClock{at: time.Now().Truncate(time.Millisecond)} }

// startRelays starts the session relays over the rig's session-consumer connection as main starts
// them (startSessionRelays), for machineID and not yet holding the durable binding, and makes the
// rig's sweep the one main makes over them (newSessionConsumerSweep), which they hand the list of
// each gain of the binding.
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

// awaitBindingList waits until the relays have handed the rig's sweep the list they made when the
// task gained the durable binding (sessionConsumerSweep.bindingListed), so the pass the row runs
// next is the first after that gain.
func (rig *sweepRig) awaitBindingList(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the relays to hand the sweep the list of the binding they gained", func() bool {
		rig.sweep.mu.Lock()
		defer rig.sweep.mu.Unlock()
		return !rig.sweep.owed && rig.sweep.bound != nil
	})
}

// sweepLoop is the rig's sweep loop as main starts it (startSessionConsumerSweep), on a fake clock
// that only the loop arms, so the row moves it through the loop's instants (intervals).
type sweepLoop struct{ clock *clocktest.Fake }

// newSweepLoopClock is a loop's clock, standing at a moment on no whole interval.
func newSweepLoopClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 9, 9, 30, 1, 250_000_000, time.UTC))
}

// startLoop starts the rig's sweep loop on clk, with the deployed interval and a phase of the
// rig's own, hooking the sweep on the rig's session cache's lapses and observed deletes as main
// does; a rig whose sweep is nil, an edge listener's, runs the retry by name alone. The loop ends
// with the row.
func (rig *sweepRig) startLoop(t *testing.T, clk *clocktest.Fake) *sweepLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	interval := defaultSessionConsumerSweepInterval
	done := startSessionConsumerSweep(ctx, clk, rig.deps.consumers, rig.deps, rig.sweep, rig.harness.sessions, interval, sweepPhase(rig.inbox, interval))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the sweep's loop to return", done)
	})
	return &sweepLoop{clock: clk}
}

// intervals moves the loop's clock to each of its next n instants once the loop has armed its
// wait for it, and returns once the loop has armed its wait after the last: the loop arms the
// next wait only after the pass of an instant returns, so every pass the instants began is done.
func (l *sweepLoop) intervals(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		armed := l.clock.AwaitArmed(t, fmt.Sprintf("the sweep's loop to wait for its next instant (%d of %d)", i+1, n), 1)
		l.clock.Set(armed[0])
	}
	l.clock.AwaitArmed(t, "the sweep's loop to wait again once its last pass returned", 1)
}

// listWire is the wire's record of the stream's consumer lists ($JS.API.CONSUMER.LIST of the
// stream), as a connection of its own subscribed to that subject sees them. It attributes each
// request to the session-consumer connection whose inbox prefix its reply subject carries
// (bus.WithInboxPrefix), as watchJetStreamAPI attributes a request by its response inbox, and
// counts what one connection sent up to a mark that connection publishes after it (through): the
// server hands one connection's messages on in the order it took them.
type listWire struct {
	t        *testing.T
	messages chan *natsgo.Msg
	mark     string
	sent     map[string]consumerLists
}

// consumerLists is what one connection sent of the consumer list: lists counts each list it began
// (a request at offset 0), pages every request of a list, and grantProbes each probe of the grant
// (bus.SessionConsumers.ProbeConsumerCalls, a request at offset math.MaxInt32), which reads no
// consumer and is counted apart.
type consumerLists struct{ lists, pages, grantProbes int }

// since is what was sent after before, an earlier reading of the same connection.
func (c consumerLists) since(before consumerLists) consumerLists {
	return consumerLists{lists: c.lists - before.lists, pages: c.pages - before.pages, grantProbes: c.grantProbes - before.grantProbes}
}

func (c consumerLists) String() string {
	return fmt.Sprintf("%d lists in %d requests, and %d grant probes", c.lists, c.pages, c.grantProbes)
}

// watchConsumerLists starts the wire on conn, a connection of the row's own to the rig's server,
// and returns it ready: its subscriptions are flushed, so every list sent after it returns is the
// wire's to see.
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

// through reads the wire up to a mark published now on delivery's session-consumer connection,
// whose inbox prefix is inbox, and returns every list that connection sent since the wire began.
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

// passCounting runs one pass of the rig's sweep and returns the lists it sent, as the wire saw
// them.
func (rig *sweepRig) passCounting(t *testing.T, wire *listWire) consumerLists {
	t.Helper()
	before := wire.through(rig.deps.consumers, rig.inbox)
	rig.sweep.pass(context.Background())
	return wire.through(rig.deps.consumers, rig.inbox).since(before)
}

// requireCauseKept runs the passes each row of TestTheSweepKeepsItsCauseUntilAPassFinishes ends
// with, once the row's fault is gone and with no new cause: the next pass lists again and deletes
// the consumer of ended, and the pass after it, with no cause left, lists nothing.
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

// trustedSessions is the session registry as a listener whose copy of the bucket follows it reads
// it: every answer is the real registry's but the copy's readiness, which a row that swapped the
// registry's bucket handle (swapSessionHandle) took away with the watcher it retired.
type trustedSessions struct{ sweptSessions }

func (trustedSessions) CacheReady() bool { return true }
func (trustedSessions) NeedsRead() bool  { return false }
func (trustedSessions) Servable() error  { return nil }

// silentLeaderKV is the session bucket whose stream leader does not answer a read of key while
// silent holds; every other read is the bucket's own, a leader read through leader, the handle it
// stands over.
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

// lastResumeRecord is the stream sequence of sessionID's newest resume record
// (bus.SessionResumeSubject), which a consumer's delete writes before it removes the consumer; 0
// when the stream holds none.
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

// While every session lives and no cause is armed, the sweep lists nothing: three listeners,
// each holding its machine's durable binding, make the one list the relays make when each gains
// that binding, which its sweep's first pass reads, and then ten intervals of each list nothing.
// The wire attributes every list to the session-consumer connection that sent it. The grant probe
// the kept role sweep's takeover pass sends before it runs (holdsConsumerGrant), on the same
// connection, is counted apart, and stays at most one each noGrantBackoff, as before.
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
		// The grant's answer stands for noGrantBackoff on the delivery's clock (sessionDelivery.now),
		// which here is the loop's, so the ten intervals below cross it as a deployment's do.
		rig.deps.consumers.now = clk.Now
		rig.register(t, fmt.Sprintf("ses_sweep_lives_%d", i+1))
		relays := rig.startRelays(t, machineID)
		loop := rig.startLoop(t, clk)
		relays.setOwned(true)
		rig.awaitBindingList(t)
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

// The relays list the stream's consumers once when the task gains its machine's durable binding,
// and the sweep's first pass after that gain reads that list rather than making its own: a start
// costs one list, and that list still retires the consumer of a session whose record left the
// bucket while no listener swept, and keeps a live session's.
func TestTheSweepsFirstPassUsesTheListOfTheDurableBinding(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	// The bucket keeps its records for an hour, so no record lapses and the list of the binding is
	// the one cause of the pass below.
	rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	const ended, live = "ses_sweep_binding_ended", "ses_sweep_binding_live"
	rig.register(t, ended)
	rig.register(t, live)
	// The record leaves the bucket with no delete of its consumer, as a listener that died with
	// its sessions leaves it.
	if err := rig.harness.sessions.Delete(testwait.Context(t), ended); err != nil {
		t.Fatalf("delete %s's record: %v", ended, err)
	}
	rig.requireState(t, ended, session.Gone)
	relays := rig.startRelays(t, "test-machine")
	loop := rig.startLoop(t, newSweepLoopClock())
	before := wire.through(rig.deps.consumers, rig.inbox)

	relays.setOwned(true)
	rig.awaitBindingList(t)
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

// A session record the bucket's maximum age drops, with no delete, took no consumer with it: the
// session cache's own lapse of that record arms the sweep, which lists at its next pass and
// deletes the consumer, and lists nothing at once nor after.
func TestTheSweepListsAfterARecordLeavesUnreaped(t *testing.T) {
	t.Parallel()
	t.Run("a refill entirely between intervals", checkSweepRefillRecovery)
	url := testnats.URL(t)
	rig := newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock())
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	const lapsing = "ses_sweep_unreaped"
	rig.register(t, lapsing)
	loop := rig.startLoop(t, newSweepLoopClock())
	// The first pass of a sweep that got no list of the binding lists, finds every session live,
	// and settles; the next lists nothing.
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

// Three causes armed inside one interval cost the next pass one list, which deletes the consumer
// each cause was for.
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
	// The registry's own expiry timer may drop some of them first, as a deployed one does.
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

// A pass that could not finish keeps its cause: it could not list, did not run on a copy that is
// not to be trusted or under a grant the server refuses, or left the consumer of a gone session
// standing past its cap, on a leader read that did not answer, or on a record the bucket still
// holds. In each row the rig's sweep is new, so its first pass lists; once the fault is gone, a
// later pass with no new cause lists again and deletes what is left, and the pass after it lists
// nothing.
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
		// The list's bound runs on the delivery's clock, which the row moves once the list is lost.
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
		const sessions, wantRemaining = 300, 44 // One pass may delete 256.
		ctx := testwait.Context(t)
		// Seed the backlog the sweep sees after the session records have expired. The
		// other rows drive registration and expiry; this row needs only the real consumers.
		for i := range sessions {
			sessionID := fmt.Sprintf("ses_sweep_cap_%03d", i)
			if _, err := rig.deps.consumers.consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
				t.Fatalf("seed consumer of %s: %v", sessionID, err)
			}
		}
		if listed, err := rig.consumers.ListSessionConsumers(ctx); err != nil || len(listed) != sessions {
			t.Fatalf("before the sweep the stream lists %d session consumers, %v; want %d", len(listed), err, sessions)
		}
		wire := watchConsumerLists(t, testnats.Connect(t, url))

		if sent := rig.passCounting(t, wire); sent.lists != 1 || sent.pages != 2 {
			t.Fatalf("the first pass sent %s, want one list across two pages", sent)
		}

		if listed, err := rig.consumers.ListSessionConsumers(ctx); err != nil || len(listed) != wantRemaining {
			t.Fatalf("after the first pass the stream lists %d session consumers, %v; want %d", len(listed), err, wantRemaining)
		}
		if sent := rig.passCounting(t, wire); sent.lists != 1 {
			t.Fatalf("the pass after hitting the cap sent %s, want one list: the cause still stands", sent)
		}
		if listed, err := rig.consumers.ListSessionConsumers(ctx); err != nil || len(listed) != 0 {
			t.Fatalf("after the second pass the stream lists %d session consumers, %v; want none", len(listed), err)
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
		// The registry's watcher is retired before its bucket handle is swapped, as every caller of
		// swapSessionHandle retires it, so the copy's readiness is answered as a following copy's.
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
		// The bucket keeps its records for an hour, past the lapse below, so the record stands while
		// the windows the registry judges age by have long passed.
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
		// The relay counts every list the session-consumer connection sends, the ones the server
		// refuses among them, which reach no subscriber.
		relay := testnats.StartUnansweredRelayOn(t, grant.URL, list)
		credentials := []bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}
		rig := newSweepRigVia(t, grant.URL, relay.URL(), sweepRecordTTL, heldSweepClock(), credentials...)
		// The refusal episode runs on the delivery's clock of the no-grant backoff.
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

// A consumer whose delete failed - the reaper's, a clean stop's or a sweep pass's - keeps its
// name, and the next interval deletes it by that name with no list, on a shared listener and on an
// edge one, which runs no pass. So does, on a shared listener, the consumer of a session whose
// record the reaper of another listener deleted while that listener's user may not delete session
// consumers: its delete is refused and keeps no name there, and the shared listener reads the
// record's end as a delete it observed and did not make. The retry is the same delete: it confirms
// against the bucket's leader that no record stands, so the consumer of a session that registered
// again meanwhile stays, and it records the consumer's resume floor before it removes it.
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
		// Both records leave the bucket with no delete of their consumers, which the sweep's first
		// pass then finds gone.
		for _, sessionID := range []string{gone, back} {
			if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatalf("delete %s's record: %v", sessionID, err)
			}
		}
		failDeletes(t, rig, func() { loop.intervals(t, 1) })
	}
	// refusedElsewhere is the reaper of another listener on the rig's server whose user may not
	// read or delete a session consumer: the server refuses each such call as it refuses every
	// call a grant leaves out (bus.ErrPublishDenied), so that listener keeps no name, and the rig's
	// listener reads each record's end as a delete it observed (session.SessionRegistry.OnDelete),
	// which arms no list.
	refusedElsewhere := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		reaping := newSweepRigVia(t, rig.url, rig.url, time.Hour, heldSweepClock())
		for _, sessionID := range []string{gone, back} {
			testwait.Until(t, "the reaping listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
				_, state := reaping.harness.sessions.Lookup(sessionID)
				return state, state == session.Live
			})
		}
		// For the work of one delivery OnChange's functions run after OnDelete's, so a record the
		// rig's copy reports gone here is one whose name the sweep has kept already (keepObserved).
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
			// The bucket keeps its records for an hour, so a record leaves only by a delete.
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
			// The session that registered again holds a record the bucket's leader answers, so the
			// retry keeps its consumer.
			rig.requireConsumer(t, back)
		})
	}
}

// A listener whose NATS user may not manage session consumers - the listener beside envoy-dispatch,
// which shares Dispatch's user, and one connecting as a host user (natsgrant.Host) - runs the
// sweep's passes over the shared session bucket, so its session copy observes every record delete
// another listener makes. It keeps the name of none of them for its retry by name: not before its
// first refusal, not while a refusal episode stands, and not once that episode ended, even after
// the route's cleanup of an absent session returns success without making a consumer call. Its retry
// then makes no call. A name it kept would be tried once an episode and refused, which starts the
// next episode and leaves the rest untried, so the names would grow for the life of the process;
// the listeners that hold the grant try those consumers instead
// (TestTheSweepDeletesTheConsumerOfASessionThatAListenerWithoutTheGrantReaped). The control is the
// same listener once the server has answered a session consumer call of its own, as a registration's
// create does: the next record delete it observes keeps the session's name.
func TestAListenerThatNeverHeldTheConsumerGrantKeepsNoObservedDelete(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	// The bucket keeps its records for an hour, so a record leaves only by a delete.
	registering := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	observing := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	// The refusal episode runs on the observing delivery's clock of the no-grant backoff.
	episodes := clocktest.New(time.Now())
	observing.deps.consumers.now = episodes.Now
	// The server refuses each consumer call of the observing listener's user as it refuses every
	// call a grant leaves out (bus.ErrPublishDenied), and calls counts each one the listener makes.
	var calls atomic.Int32
	refused := func(string) error {
		calls.Add(1)
		return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied)
	}
	observing.deps.consumers.consumers.SetInfoFault(refused)
	observing.deps.consumers.consumers.SetDeleteSendFault(refused)
	// The hook a listener that runs the sweep's passes sets on its session copy
	// (startSessionConsumerSweep). For the work of one delivery OnChange's functions run after
	// OnDelete's, so a record the observing copy reports gone here is one keepObserved was told of.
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
	// deregister drives the DELETE route and waits for its asynchronous consumer cleanup.
	observing.deregister(t, "ses.no.consumer", "")
	if made := calls.Load(); made != 0 {
		t.Fatalf("the cleanup of a session that names no consumer made %d consumer calls, want none", made)
	}
	if observing.deps.consumers.consumerGrantHeld() {
		t.Fatal("the cleanup that made no consumer call recorded the session-consumer grant as held")
	}
	// observe deletes sessionID's record on the registering listener and returns once the
	// observing listener's copy reads it gone.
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
	// kept is every name the observing listener holds for its retry by name (failedDeletes).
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

	// The control. The server answers the observing listener's create during its own registration,
	// and the registering listener then deletes the session's record.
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

// An edge listener runs no sweep pass: over ten intervals it lists nothing, and the consumer of a
// session whose record left the bucket with no delete stands, for a shared listener's pass to
// delete.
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

// A disconnect and a whole refill can fall between sweep intervals while the machine binding
// stays held. A missing row must arm cleanup even before its local deadline; an unchanged refill
// must arm nothing. No untrusted pass or new binding list can supply the cause in these rows.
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
			// Moving only the watcher's clock past its stale bound makes Servable's return to nil
			// a completed-refill barrier, not permission to serve the old copy inside that bound.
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
				// A stream-subject purge removes the record with no KV delete or purge marker, as
				// MaxAge does. The registry's own clock stays before the cached deadline.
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

// An untrusted pass arms cleanup even after a sweep settled with no binding list left. A grant
// refusal alone does not create such a cause: clearing that episode must not make a settled sweep
// list again.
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
			pending, bound := rig.sweep.pendingLocked(), rig.sweep.bound != nil
			rig.sweep.mu.Unlock()
			if settled.lists != 1 || pending || bound {
				t.Fatalf("precondition: lists %s, pending %v, binding list held %v; want one list and no cause or binding list", settled, pending, bound)
			}
			// A delivered delete reports no lapse and deletes no consumer here, so only the
			// untrusted pass below can arm the cleanup.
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
			// Two more intervals outlast the refusal backoff on this same clock. A refusal-only
			// pass must still create no cause once that backoff ends.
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

// A listener whose NATS user may not manage session consumers - the listener beside envoy-dispatch,
// which shares Dispatch's user, and one connecting as a host user (natsgrant.Host) - still runs the
// session reaper over the shared session bucket, which its grant writes. When its reaper deletes
// the record of a session that ended without deregistering, its own delete of that session's
// consumer is refused for want of the grant, which keeps no name for the retry, and a shared
// listener reads the record's end as a delete it observed. The sweep must still delete that
// consumer and record its resume floor: the server's inactive threshold would remove it with no
// floor, and the session, coming back by id, would be created again at the stream's end and lose
// every message stored while it was away (bus.InactiveThresholdFor).
func TestTheSweepDeletesTheConsumerOfASessionThatAListenerWithoutTheGrantReaped(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	// The bucket keeps its records for an hour, so the record leaves only by the reaper's delete.
	shared := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	reaping := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	const ended = "ses_sweep_reaped_without_the_grant"
	shared.register(t, ended)
	loop := shared.startLoop(t, newSweepLoopClock())
	// The first pass of a sweep that got no list of the binding lists, finds the session live and
	// settles.
	loop.intervals(t, 2)
	testwait.Until(t, "the reaping listener's copy to hold the record of "+ended, func() (session.State, bool) {
		_, state := reaping.harness.sessions.Lookup(ended)
		return state, state == session.Live
	})
	// The reaping listener's user may not read or delete a session consumer: the server refuses
	// each call as it refuses every call a grant leaves out (bus.ErrPublishDenied).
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

// heldLive is the session registry with sessionID read live while held is set, whatever its record
// says: a session a pass passes over as live, whose lapse the row then sends while the pass runs.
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

// dropRecord removes sessionID's record from the bucket as the bucket's maximum age removes one,
// leaving its key with no message and no delete marker (a purge of the key's subject on the
// bucket's stream), so the watcher hears nothing and every session copy still holds the row.
func (rig *sessionConsumerRig) dropRecord(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, sessionID)}); err != nil {
		t.Fatalf("remove the record of %s from the bucket: %v", sessionID, err)
	}
}

// lapse ends sessionID's record as the bucket's maximum age does, with no delete (dropRecord), then
// moves the registry's clock past it, and the session cache's prune reports the lapse to the
// sweep (lapsed), hooked as main hooks it (startSessionConsumerSweep), which arms its next list.
func (rig *sweepRig) lapse(t *testing.T, sessionID string) {
	t.Helper()
	rig.dropRecord(t, sessionID)
	t.Cleanup(rig.harness.sessions.OnLapse(rig.sweep.lapsed))
	armed := rig.sweepArms()
	rig.now.advance(sweepLapse)
	rig.harness.sessions.PruneLapsed()
	testwait.Eventually(t, "the sweep to hear the lapse of "+sessionID, func() bool { return rig.sweepArms() > armed })
}

// sweepArms is the count of causes the rig's sweep has armed (sessionConsumerSweep.arms).
func (rig *sweepRig) sweepArms() uint64 {
	rig.sweep.mu.Lock()
	defer rig.sweep.mu.Unlock()
	return rig.sweep.arms
}

// sessionEnds is how many end lines of sessionID lines holds, by how.
func sessionEnds(t *testing.T, lines *eventlinetest.Lines, sessionID string) map[eventline.SessionEndHow]int {
	t.Helper()
	ends := map[eventline.SessionEndHow]int{}
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.session_end" && entry["session"] == sessionID {
			how, _ := entry["how"].(string)
			ends[eventline.SessionEndHow(how)]++
		}
	}
	return ends
}

// requireSessionEnds fails the row unless lines holds exactly want of sessionID's end lines, by
// how, once what came first has happened.
func requireSessionEnds(t *testing.T, lines *eventlinetest.Lines, sessionID, what string, want map[eventline.SessionEndHow]int) {
	t.Helper()
	if got := sessionEnds(t, lines, sessionID); !maps.Equal(got, want) {
		t.Fatalf("%s the Log holds the end lines %v of %s, want %v", what, got, sessionID, want)
	}
}

// requireLapsedLines fails the row unless lines holds want lapsed end lines of sessionID, once what
// came first has happened.
func requireLapsedLines(t *testing.T, lines *eventlinetest.Lines, sessionID, what string, want int) {
	t.Helper()
	if got := sessionEnds(t, lines, sessionID)[eventline.SessionEndLapsed]; got != want {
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
		// The cache can report one lapse twice (session.SessionRegistry.OnLapse): a delete after
		// the second finds the consumer gone, and the passes after it list nothing of it.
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
		// The next interval, as the sweep's loop runs it: the retry by name fails again, and the
		// pass after it lists, here for another session's lapse, as a pass of the fresh mode lists
		// with no cause at all.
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
		// The fresh mode clears the record's current once the server deleted it
		// (consumernames.Names.Delete), and a bucket that takes no message refuses that clear.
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
		// The session registers again and ends by a delete of its record, as its delete route ends
		// it, before any retry by name has run.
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
		// The lapse of during reaches the sweep inside the pass, at its delete of before's consumer:
		// whichever of the two the pass took first, it passed during over as live.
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
		requireSessionEnds(t, lines, lapsing, "once the stop's delete took the consumer", lapsed)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		requireSessionEnds(t, lines, lapsing, "after a retry and a pass", lapsed)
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
		requireSessionEnds(t, lines, lapsing, "once the other listener's pass took the consumer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
		// The session registers again here and stops cleanly before this listener's retry by name.
		rig.register(t, lapsing)
		rig.deregister(t, lapsing, "")
		rig.requireNoConsumer(t, lapsing)
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1, eventline.SessionEndCleanStop: 1}
		requireSessionEnds(t, lines, lapsing, "once the later registration's stop took its consumer", ended)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
		rig.sweep.pass(ctx)
		requireSessionEnds(t, lines, lapsing, "after a retry and a pass", ended)
	})
	t.Run("a listener that started after the lapse", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_restarted"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		// Its copy's first read finds no record of the session, so it hears no lapse of it.
		started := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		testwait.Eventually(t, "the started listener's copy to finish its first read", started.harness.sessions.CacheReady)
		started.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		lapsed := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}
		requireSessionEnds(t, lines, lapsing, "once the started listener's pass took the consumer", lapsed)
		rig.sweep.pass(ctx)
		requireSessionEnds(t, lines, lapsing, "after the pass of the listener that heard the lapse", lapsed)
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
		// The server has removed the consumer, and the stop's delete holds its answer while each
		// listener's pass runs, each of which then lists no consumer of the session.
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
		requireSessionEnds(t, lines, lapsing, "once the stop's delete had its answer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
	})
	// stoppedRecord stops a session cleanly on rig while its consumer delete fails, so the record's
	// delete marker stands and the consumer stays, and then has take delete that consumer.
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
		requireSessionEnds(t, lines, stopped, "once the stop deleted the record", ended)
		testwait.Until(t, "the other listener's copy to read "+stopped+" gone", func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(stopped)
			return state, state == session.Gone
		})
		take(ctx, rig, other)
		rig.requireNoConsumer(t, stopped)
		requireSessionEnds(t, lines, stopped, "once a later delete took the consumer", ended)
	}
	t.Run("a stopped record whose consumer another listener's pass takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, _, other *sweepRig) { other.sweep.pass(ctx) })
	})
	t.Run("a stopped record whose consumer the retry takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, rig, _ *sweepRig) { rig.deps.consumers.retryFailedDeletes(ctx, rig.deps) })
	})
}
