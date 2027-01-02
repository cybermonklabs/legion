//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type entryCopy struct {
	mu     sync.Mutex
	behind chan struct{}
	fails  atomic.Bool
	reads  atomic.Int64
	marked atomic.Int64
}

type markedRead struct{}

var errSessionBucketUnanswered = errors.New("the leader of the session bucket does not answer")

func (c *entryCopy) hold(t *testing.T) (follow func()) {
	t.Helper()
	behind := make(chan struct{})
	c.mu.Lock()
	c.behind = behind
	c.mu.Unlock()
	follow = sync.OnceFunc(func() { close(behind) })
	t.Cleanup(follow)
	return follow
}

func (c *entryCopy) refuse(t *testing.T) (answer func()) {
	t.Helper()
	follow := c.hold(t)
	c.fails.Store(true)
	return func() {
		c.fails.Store(false)
		follow()
	}
}

func (c *entryCopy) awaitFollowing() {
	c.mu.Lock()
	behind := c.behind
	c.mu.Unlock()
	if behind != nil {
		<-behind
	}
}

func (c *entryCopy) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), entryCopyKV{KeyValue: kv.WatchHandle(), copy: c}, entryCopyStreams{JetStream: kv.Streams(), copy: c})
}

type entryCopyKV struct {
	jetstream.KeyValue
	copy *entryCopy
}

func (kv entryCopyKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(held.updates)
		for entry := range watcher.Updates() {
			kv.copy.awaitFollowing()
			held.updates <- entry
		}
	}()
	return held, nil
}

type entryCopyStreams struct {
	jetstream.JetStream
	copy *entryCopy
}

const copyProbesItsStreamEvery = 2 * time.Second

func readsAtMost(took time.Duration) int64 {
	return int64(took/entriesReadEvery) + 1 + int64(took/copyProbesItsStreamEvery) + 1
}

func (s entryCopyStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if name == "KV_"+bus.SessionBucket {
		s.copy.reads.Add(1)
		if ctx.Value(markedRead{}) != nil {
			s.copy.marked.Add(1)
		}
		if s.copy.fails.Load() {
			return nil, errSessionBucketUnanswered
		}
	}
	return s.JetStream.Stream(ctx, name)
}

// TestAnEdgeKeepsAnEventThatItsCopyOfTheSessionsEntryIsTooOldToJudge: a session registers with INFRA
// through the edge listener that relays it, and then with INFRA and PRIV through another replica. An
// event of PRIV reaches the first while its own list and its copy of the session's entry still name
// INFRA alone. It waits, and the session gets it once it has registered through the first again.
func TestAnEdgeKeepsAnEventThatItsCopyOfTheSessionsEntryIsTooOldToJudge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		behind func(*entryCopy, *testing.T) func()
	}{
		{"the copy does not catch up", (*entryCopy).hold},
		{"the leader of the session bucket does not answer", (*entryCopy).refuse},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			copied := &entryCopy{}
			c := newSwapCase(t, session.WithSessionBucketWrap(copied.wrap))
			other := c.anotherEdge(t, "test-machine")
			wider := c.token("INFRA", "PRIV")
			c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
			c.requireNone(t)

			follow, before := row.behind(copied, t), copied.reads.Load()
			other.register(t, http.StatusOK, wider, c.topics("INFRA", "PRIV")...)
			stored := c.awaitWaiting(t, func() contracts.Envelope { return c.record(t, "PRIV", true) })
			if entry, err := c.rig.deps.sessions.Get(accessSession); err != nil || !slices.Equal(entry.Projects, []string{"INFRA"}) {
				t.Fatalf("UNKNOWN: the relaying listener's copy of the entry names %v, %v, want INFRA alone: it followed the registration", entry.Projects, err)
			}
			testwait.Eventually(t, "the listener to read a second time how far its copy reaches", func() bool { return copied.reads.Load() > before+1 })
			follow()
			c.requireWaiting(t)

			c.register(t, http.StatusOK, wider, c.topics("INFRA", "PRIV")...)
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.requireNone(t)
		})
	}
}

// TestAnEventBehindABurstThatAnEdgeWithholdsArrives: forty messages of a project that the session
// does not hold, more than two relay windows, stand before one it may read. The edge listener ends
// them all, by no more than one read of the session bucket a second, and the last one arrives.
func TestAnEventBehindABurstThatAnEdgeWithholdsArrives(t *testing.T) {
	t.Parallel()
	copied := &entryCopy{}
	url := testnats.URL(t)
	c := &accessCase{rig: newEdgeRigServingOn(t, []string{"INFRA", "PRIV"},
		newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil, session.WithSessionBucketWrap(copied.wrap)))}
	c.rig.deps.consumers.consumers.SetMaxAckPending(relayEdgeInFlight)
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
	c.requireNone(t)

	const burst = 40
	own := contracts.LegacyAgentSubject(accessSession)
	before, began := copied.reads.Load(), time.Now()
	for range burst {
		c.rig.storeOn(t, own, contracts.AgentSubject("PRIV", accessSession))
	}
	last := c.record(t, "INFRA", true)
	requireFrames(t, c.standIn.receive(t, 1), last)
	arrived := time.Since(began)
	c.awaitEnded(t)
	took, reads := time.Since(began), copied.reads.Load()-before
	t.Logf("the event behind %d withheld ones arrived after %s; all had ended after %s, by %d reads of the session bucket", burst, arrived.Round(time.Millisecond), took.Round(time.Millisecond), reads)
	if most := readsAtMost(took); reads < 1 || reads > most {
		t.Errorf("the edge listener read the session bucket's stream %d times in %s, want 1 to %d", reads, took, most)
	}
	if got := c.rig.withheld(t, withheldProjectNotHeld); got != burst {
		t.Errorf("the edge listener ended %d messages as of a project the session does not hold, want %d", got, burst)
	}
}

// TestAListenerKeepsAPrivateRecordThatItsCopyOfTheSessionsEntryIsTooOldToJudge: a session registers
// with INFRA alone, and then with INFRA and PRIV through another replica. A record of the private
// project PRIV reaches the replica that relays the session while that one's copy of the entry still
// names INFRA alone. It waits, and the session gets it once the copy has followed.
func TestAListenerKeepsAPrivateRecordThatItsCopyOfTheSessionsEntryIsTooOldToJudge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		behind func(*entryCopy, *testing.T) func()
	}{
		{"the copy does not catch up", (*entryCopy).hold},
		{"the leader of the session bucket does not answer", (*entryCopy).refuse},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			copied := &entryCopy{}
			c := newSharedCase(t, copied, 20*time.Millisecond)
			records := contracts.DispatchRecordTopicPrefix + ">"
			c.register(t, http.StatusOK, c.token("INFRA"), records)
			c.requireNone(t)
			replica, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1))
			if err != nil {
				t.Fatalf("open the other replica's session registry: %v", err)
			}
			t.Cleanup(replica.StopWatch)

			follow, before := row.behind(copied, t), copied.reads.Load()
			c.registerElsewhere(t, replica, http.StatusOK, c.token("INFRA", "PRIV"), records)
			stored := c.awaitWaiting(t, func() contracts.Envelope { return c.record(t, "PRIV", true) })
			if entry, err := c.rig.deps.sessions.Get(accessSession); err != nil || !slices.Equal(entry.Projects, []string{"INFRA"}) {
				t.Fatalf("UNKNOWN: the relaying listener's copy of the entry names %v, %v, want INFRA alone: it followed the registration", entry.Projects, err)
			}
			testwait.Eventually(t, "the listener to read a second time how far its copy reaches", func() bool { return copied.reads.Load() > before+1 })
			follow()
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.requireNone(t)
		})
	}
}

// TestAnEventBehindABurstThatAListenerWithholdsArrives: 1,500 records of a private project that the
// session's token does not name, more than its consumer has waiting at one time, stand before one it
// may read, and the session follows the records of every project. The last one arrives. The listener
// ends each of the others at its second delivery, or its third where the read of its copy that places
// it began a second after the first, by no more than one read of the session bucket a second.
func TestAnEventBehindABurstThatAListenerWithholdsArrives(t *testing.T) {
	t.Parallel()
	copied := &entryCopy{}
	c := newSharedCase(t, copied, relayNakDelay)
	c.register(t, http.StatusOK, c.token("INFRA"), contracts.DispatchRecordTopicPrefix+">")
	c.requireNone(t)
	c.awaitEnded(t)

	const burst = bus.SessionConsumerMaxAckPending * 3 / 2
	delivered, before, began := c.consumer(t).Delivered.Consumer, copied.reads.Load(), time.Now()
	for range burst {
		c.record(t, "PRIV", true)
	}
	stored := time.Since(began)
	last := c.record(t, "INFRA", true)
	requireFrames(t, c.standIn.receive(t, 1), last)
	arrived := time.Since(began)
	c.awaitEnded(t)
	took, reads, deliveries := time.Since(began), copied.reads.Load()-before, int(c.consumer(t).Delivered.Consumer-delivered)-1
	t.Logf("the event behind %d withheld ones, which took %s to store, arrived after %s; all had ended after %s, by %d deliveries and %d reads of the session bucket",
		burst, stored.Round(time.Millisecond), arrived.Round(time.Millisecond), took.Round(time.Millisecond), deliveries, reads)
	if most := readsAtMost(took); reads < 1 || reads > most {
		t.Errorf("the listener read the session bucket's stream %d times in %s, want 1 to %d", reads, took, most)
	}
	if deliveries > 3*burst {
		t.Errorf("the %d withheld records were delivered %d times, want 3 times each at most", burst, deliveries)
	}
	if got := c.private.withheld(t, withheldPrivateProject); got != burst {
		t.Errorf("the listener ended %d records as of a private project the session's token does not name, want %d", got, burst)
	}
}

func newSharedCase(t *testing.T, copied *entryCopy, nakDelay time.Duration) *accessCase {
	t.Helper()
	url := testnats.URL(t)
	private := newPrivateRigWith(t, privateRigOptions{nakDelay: nakDelay,
		relay: newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil, session.WithSessionBucketWrap(copied.wrap))})
	private.makePrivate(t, "PRIV")
	return &accessCase{private: private, rig: private.edgeRig, standIn: startSessionStandIn(t, private.url, accessSession, answerDone)}
}

func (r *edgeRig) storeOn(t *testing.T, subject, topic string) {
	t.Helper()
	if _, err := r.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(topic, "edge-stored-"+topic))); err != nil {
		t.Fatalf("store a message of %s on %s: %v", topic, subject, err)
	}
}

// TestAListenerReadsHowFarItsCopyReachesOnceASecond: the first message to place is read for at once.
// One that is stored after that read is placed by the next, a second later, and one read places every
// message stored before it. A place in another stream, or in none, is never covered. The copy looks at
// its stream every two seconds by itself, and those looks do not count.
func TestAListenerReadsHowFarItsCopyReachesOnceASecond(t *testing.T) {
	t.Parallel()
	copied := &entryCopy{}
	c := newSwapCase(t, session.WithSessionBucketWrap(copied.wrap))
	still := clocktest.New(time.Unix(0, 0))
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), markedRead{}, true))
	entries := &storedEntries{sessions: c.rig.deps.sessions, stream: c.rig.deps.consumers.consumers, clock: func() clock.Clock { return still },
		logger: c.rig.harness.config.logger, ctx: ctx, runs: &inflight{}}
	t.Cleanup(func() {
		cancel()
		if !entries.runs.wait(testwait.Context(t)) {
			t.Error("a read of the session bucket outlived its listener")
		}
	})
	streamID, err := c.rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	store := func() storedMessagePlace {
		t.Helper()
		_, seq := c.rig.storeEvent(t, contracts.LegacyAgentSubject(accessSession))
		return storedMessagePlace{streamID: streamID, seq: seq}
	}
	covered := func(what string, place storedMessagePlace) {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return entries.cover(place) })
	}
	first := store()
	entries.ask(first)
	covered("the first message to be placed", first)

	second, third := store(), store()
	if entries.cover(second) {
		t.Fatal("a message stored after the read is placed by it")
	}
	entries.ask(second)
	still.AwaitArmedAt(t, "the next read", still.Now().Add(entriesReadEvery))
	entries.ask(third)
	if reads := copied.marked.Load(); reads != 1 {
		t.Fatalf("%d reads of the session bucket within the first second, want 1", reads)
	}
	still.Advance(entriesReadEvery)
	covered("the later messages to be placed", third)
	if reads := copied.marked.Load(); reads != 2 || !entries.cover(second) || !entries.cover(first) {
		t.Fatalf("after %d reads the second message is placed %t and the first %t, want 2 reads that place both", reads, entries.cover(second), entries.cover(first))
	}
	for _, place := range []storedMessagePlace{{seq: first.seq}, {streamID: streamID}, {streamID: streamID + "-made-anew", seq: first.seq}, {streamID: streamID, seq: third.seq + 1}} {
		if entries.cover(place) {
			t.Errorf("the read places the message %+v", place)
		}
	}
}

// TestAnEdgeKeepsALossThatItsCopyOfTheEntryIsTooOldToPermit: a message of PRIV expired while the edge
// listener's list and its copy of the session's entry name INFRA alone. The session is told nothing
// yet, the loss stays on its record, and it is told once both name PRIV.
func TestAnEdgeKeepsALossThatItsCopyOfTheEntryIsTooOldToPermit(t *testing.T) {
	t.Parallel()
	const reader = "ses_edge_loss"
	rules := newRulesBothWays(t, reader)
	relays := &sessionRelays{sessions: rules.sessions, delivery: &sessionDelivery{}, repositories: &edgeRepositories{now: time.Now}}
	holds := func(projects ...string) {
		t.Helper()
		if err := rules.sessions.Put(reader, session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true}); err != nil {
			t.Fatalf("store the session's entry of %v: %v", projects, err)
		}
		relays.delivery.admissions.admitUnstored(reader, projects)()
	}
	subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", "issue.updated")
	frame := checkedStoredFrame(t, subject, dispatchEventFrame(t, "PRIV", "issue.updated", json.RawMessage(`{"status":"done"}`), subject, ""))
	facts := relays.expiryCheckedAccessFacts(reader, bus.KeepOf(subject, nil).Origin, frame)
	expiry := &session.KnownExpiry{}
	expiry.Lose(session.ExpiryCandidate{StreamID: "notifications", Sequence: 7, AccessFacts: facts})
	holds("INFRA")
	if report, _ := expiry.Report(relays.permitsExpiry(reader), session.ExpiryReportKey(1), time.Time{}); report != nil {
		t.Fatalf("the session is told of %+v while it holds INFRA alone", report.Losses)
	}
	holds("INFRA", "PRIV")
	report, _ := expiry.Report(relays.permitsExpiry(reader), session.ExpiryReportKey(2), time.Time{})
	if want := []session.ExpiryKey{{StreamID: "notifications", Sequence: 7}}; report == nil || !slices.Equal(report.Losses, want) {
		t.Fatalf("once it holds PRIV too the session is told %+v, want the losses %+v", report, want)
	}
}

func (c *accessCase) serveSockets(t *testing.T, sessionOptions ...session.SessionRegistryOption) *relaySocketRig {
	t.Helper()
	client := relayRigClient(t, c.rig.url)
	logger := c.rig.harness.config.logger
	tokens := listenerBrokerTokens(t, c.rig.broker)
	sockets := newRelaySockets(client, tokens, logger)
	sockets.repositories, sockets.entries = c.rig.reader, c.rig.relays.entries
	if len(sessionOptions) > 0 {
		sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, append(sessionOptions, session.WithSessionReplicas(1))...)
		if err != nil {
			t.Fatalf("open the socket listener's session registry: %v", err)
		}
		t.Cleanup(sessions.StopWatch)
		ctx, cancel := context.WithCancel(context.Background())
		runs := &inflight{}
		t.Cleanup(func() {
			cancel()
			runs.wait(testwait.Context(t))
		})
		sockets.entries = &storedEntries{sessions: sessions, stream: c.rig.deps.consumers.consumers, clock: clock.Real, logger: logger, ctx: ctx, runs: runs}
	}
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, relaySockets: sockets, repositories: c.rig.reader}, "test-machine", logger)
	server := httptest.NewServer(apiAuth(listenerAPIAuth{brokers: tokens, edgeProjects: c.rig.projects, logger: logger}, routes))
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	return &relaySocketRig{client: client, sockets: sockets, server: server, broker: c.rig.broker, caller: c.rig.caller, logs: c.rig.harness.logs}
}

func newSocketCase(t *testing.T) *accessCase {
	t.Helper()
	projects := []string{"INFRA", "PRIV"}
	grant, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatalf("the edge's grant for %v: %v", projects, err)
	}
	relays := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant)
	c := &accessCase{rig: newEdgeRigServingOn(t, projects, relays, func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
	c.rig.deps.consumers.consumers.SetMaxAckPending(relayEdgeInFlight)
	return c
}

func takeSocketEvents(t *testing.T, client *relaySocketClient, want ...contracts.Envelope) {
	t.Helper()
	missing := map[string]bool{}
	for _, event := range want {
		missing[event.EventID] = true
	}
	for len(missing) > 0 {
		select {
		case frame := <-client.frames:
			delete(missing, envelopeOf(t, frame).EventID)
			answer(client, frame)
		case err := <-client.closed:
			t.Fatalf("the socket closed (%v) with %d of %d events missing", err, len(missing), len(want))
		case <-time.After(listenerWaitBound(t)):
			t.Fatalf("%d of %d events never reached the session: the relay socket ended them by its earlier token", len(missing), len(want))
		}
	}
}

// TestARelaySocketOpenedWithAnEarlierTokenKeepsTheEventsOfAProjectTheSessionGained: a session's relay
// socket was opened with a token of INFRA, and the session has since registered with INFRA and PRIV.
// Events of PRIV and one of INFRA behind them come. The socket ends none of them: it closes as with
// an expired token, and the session gets each over the socket it opens with its new token. So it does
// where the copy of the session's entry at the socket's listener still names INFRA alone.
func TestARelaySocketOpenedWithAnEarlierTokenKeepsTheEventsOfAProjectTheSessionGained(t *testing.T) {
	t.Parallel()
	for _, behind := range []bool{false, true} {
		name := "the socket's listener has the entry"
		if behind {
			name = "the socket's listener has an older entry"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, copied, follow := newSocketCase(t), &entryCopy{}, func() {}
			var options []session.SessionRegistryOption
			if behind {
				options = append(options, session.WithSessionBucketWrap(copied.wrap))
			}
			rig := c.serveSockets(t, options...)
			earlier, wider := c.token("INFRA"), c.token("INFRA", "PRIV")
			c.register(t, http.StatusOK, earlier, c.topics("INFRA")...)
			socket := rig.openWith(t, accessSession, earlier)
			socket.subscribeOwn(accessSession)
			known := c.record(t, "INFRA", true)
			takeSocketEvents(t, socket, known)

			if behind {
				follow = copied.hold(t)
			}
			c.register(t, http.StatusOK, wider, c.topics("INFRA", "PRIV")...)
			var events []contracts.Envelope
			for range relayEdgeInFlight + 4 {
				events = append(events, c.record(t, "PRIV", true))
			}
			events = append(events, c.record(t, "INFRA", true))
			if behind {
				info := func() *jetstream.ConsumerInfo {
					info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
					if err != nil {
						t.Fatalf("read the session's consumer: %v", err)
					}
					return info
				}
				from := info().Delivered.Consumer
				testwait.Eventually(t, "the socket to give the events back", func() bool { return info().Delivered.Consumer > from+2*relayEdgeInFlight })
				follow()
			}
			if code, reason := socket.closeCode(listenerWaitBound(t)); code != relaySocketCloseExpired || reason != relaySocketReasonExpired {
				t.Fatalf("the socket of the earlier token closed with %d %q, want %d %q", code, reason, relaySocketCloseExpired, relaySocketReasonExpired)
			}
			began := time.Now()
			reopened := rig.openWith(t, accessSession, wider)
			reopened.subscribeOwn(accessSession)
			takeSocketEvents(t, reopened, events...)
			t.Logf("%d events reached the session %s after it opened the socket with its new token", len(events), time.Since(began).Round(time.Millisecond))
		})
	}
}

// TestARelaySocketKeepsTheEventOfAProjectThatAClaimAddedBesideARefusedOne: a session's relay socket was
// opened with a token of INFRA. A role claim with INFRA and PRIV lands, and between its refresh of the
// session's entry and its record of the projects another claim of the session refreshes the entry and is
// refused. The entry names both projects, so the socket gives an event of PRIV back and closes, and the
// session gets the event over the socket it opens with its new token.
func TestARelaySocketKeepsTheEventOfAProjectThatAClaimAddedBesideARefusedOne(t *testing.T) {
	t.Parallel()
	c := newSocketCase(t)
	earlier, wider := c.token("INFRA"), c.token("INFRA", "PRIV")
	var refused *httptest.ResponseRecorder
	arm := c.runAt(t, afterEntryWrite, func() {
		refused = c.rig.call(t, http.MethodPost, wider, "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"INFRA.access-second","if_claim_revision":7}`)
	})
	rig := c.serveSockets(t)
	c.register(t, http.StatusOK, wider, c.topics("INFRA", "PRIV")...)
	requireStatus(t, c.claim(t, earlier), http.StatusOK, "the claim that leaves the session INFRA alone")
	c.requireStoredProjects(t, "INFRA")
	socket := rig.openWith(t, accessSession, earlier)
	socket.subscribeOwn(accessSession)
	takeSocketEvents(t, socket, c.record(t, "INFRA", true))

	arm()
	requireStatus(t, c.claim(t, wider), http.StatusOK, "the claim that lands")
	if refused == nil {
		t.Fatal("no other claim refreshed the entry before the first one recorded its projects")
	}
	requireStatus(t, refused, http.StatusConflict, "the claim of a role at a revision it does not have")
	c.requireStoredProjects(t, "INFRA", "PRIV")
	event := c.record(t, "PRIV", true)
	if code, reason := socket.closeCode(listenerWaitBound(t)); code != relaySocketCloseExpired || reason != relaySocketReasonExpired {
		t.Fatalf("the socket of the earlier token closed with %d %q, want %d %q", code, reason, relaySocketCloseExpired, relaySocketReasonExpired)
	}
	reopened := rig.openWith(t, accessSession, wider)
	reopened.subscribeOwn(accessSession)
	takeSocketEvents(t, reopened, event)
}

// TestARelaySocketWhoseNewestTokenLostAProjectStaysOpen: a session's entry names INFRA and PRIV, and
// the newest token it can get names INFRA alone. The socket opened with that token gives an event of
// PRIV back and stays open, since another token would close the next socket too. Once the session has
// registered with that token, the event ends, and the session gets what it may read.
func TestARelaySocketWhoseNewestTokenLostAProjectStaysOpen(t *testing.T) {
	t.Parallel()
	c := newSocketCase(t)
	rig := c.serveSockets(t)
	newest := c.token("INFRA")
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA", "PRIV")...)
	socket := rig.openWith(t, accessSession, newest)
	socket.subscribeOwn(accessSession)
	delivered := func() uint64 {
		t.Helper()
		info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		return info.Delivered.Consumer
	}
	from := delivered()
	c.record(t, "PRIV", true)
	testwait.Eventually(t, "the socket to give the event back more than once", func() bool { return delivered() > from+2 })
	socket.stillOpen(100*time.Millisecond, "a socket opened after the entry")
	c.register(t, http.StatusOK, newest, c.topics("INFRA")...)
	takeSocketEvents(t, socket, c.record(t, "INFRA", true))
	c.awaitEnded(t)
}

// relayByHand returns the place of the stream's last message, and a send that relays stored to the
// session's socket as that message and returns the socket's answer.
func (c *accessCase) relayByHand(t *testing.T, stored bus.SessionMessage) (storedMessagePlace, func() string) {
	t.Helper()
	var place storedMessagePlace
	var err error
	if place.streamID, place.seq, err = c.rig.deps.consumers.consumers.StreamIDAndLastSequence(testwait.Context(t)); err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	replies := testnats.Connect(t, c.rig.url)
	reply := relayFrameReceipt(accessSession)
	answers, err := replies.SubscribeSync(reply)
	if err != nil {
		t.Fatalf("subscribe to the frame's receipt: %v", err)
	}
	return place, func() string {
		t.Helper()
		frame := &natsgo.Msg{Subject: bus.DeliverSubject(accessSession), Reply: reply, Data: stored.Data,
			Header: bus.RelayFrameHeader(stored.Subject, place.seq, place.streamID, 1, time.Now(), false, bus.RelayGapRetention)}
		if err := replies.PublishMsg(frame); err != nil {
			t.Fatalf("send the frame: %v", err)
		}
		got, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("receive the socket's answer: %v", err)
		}
		return string(got.Data)
	}
}

// TestARelaySocketEndsAnEventOfAProjectTheSessionDoesNotHold: a frame of PRIV reaches the socket of a
// session whose token and whose entry name INFRA alone. The socket ends it once its listener has read
// that the copy of the entry is new enough, and stays open.
func TestARelaySocketEndsAnEventOfAProjectTheSessionDoesNotHold(t *testing.T) {
	t.Parallel()
	c := newSocketCase(t)
	rig := c.serveSockets(t)
	token := c.token("INFRA")
	c.register(t, http.StatusOK, token, c.topics("INFRA")...)
	socket := rig.openWith(t, accessSession, token)
	socket.subscribeOwn(accessSession)
	c.rig.storeEvent(t, contracts.LegacyAgentSubject("ses_socket_other"))
	_, send := c.relayByHand(t, privateRecordMessage(t, "PRIV"))
	if first := send(); first != bus.RelayReplyNak {
		t.Fatalf("the socket answers %q before its listener has read how new its copy is, want %q", first, bus.RelayReplyNak)
	}
	testwait.Eventually(t, "the socket to end the frame", func() bool { return send() == bus.RelayReplyDone })
	event := c.record(t, "INFRA", true)
	takeSocketEvents(t, socket, event)
}

// TestARelaySocketKeepsAnEventWhileARegistrationSwapsAProject: a session's relay socket was opened with
// a token of OSS. A registration swaps INFRA for PRIV, so the session's entry names OSS alone for a
// while, and a frame of a repository that INFRA and PRIV share reaches the socket then. The socket
// gives it back for as long as the registration may still run, and ends it only after that.
func TestARelaySocketKeepsAnEventWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	c := newSwapCase(t)
	rig := c.serveSockets(t, session.WithSessionClock(c.rig.harness.sessionClock.Now))
	c.registerForSwap(t)
	socket := rig.openWith(t, accessSession, c.token("OSS"))
	socket.subscribeOwn(accessSession)
	c.swapThrough(t, c)
	c.standIn.close()
	event := c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
	place, send := c.relayByHand(t, bus.SessionMessage{Subject: contracts.GithubRepositoryPrefix("acme", "pub") + ".pr.9", Data: marshalListenerEnvelope(t, event)})
	testwait.Eventually(t, "the socket's listener to read that its copy holds the entry", func() bool {
		if got := send(); got != bus.RelayReplyNak {
			t.Fatalf("the socket answers %q while the registration may still give the session the event's project, want %q", got, bus.RelayReplyNak)
		}
		return rig.sockets.entries.cover(place)
	})
	if got := send(); got != bus.RelayReplyNak {
		t.Fatalf("the socket answers %q while the registration may still give the session the event's project, want %q", got, bus.RelayReplyNak)
	}
	c.endNarrowing()
	testwait.Eventually(t, "the socket to end the frame once no registration can run", func() bool { return send() == bus.RelayReplyDone })
}
