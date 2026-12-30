//go:build testhooks

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	undecidedMachine  = "box-undecided"
	undecidedFollower = "ses_undecided_stopped"
	undecidedHanded   = "listener-box-undecided-handed"

	undecidedLastWarn  = "listener could not decide a followed message before its last delivery"
	undecidedLimitWarn = "listener could not hold followed messages for its unread copies"
)

type unreadCopyKV struct {
	jetstream.KeyValue
	release <-chan struct{}
}

func (kv unreadCopyKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(held.updates)
		<-kv.release
		for entry := range watcher.Updates() {
			held.updates <- entry
		}
	}()
	return held, nil
}

func unreadUntil(release <-chan struct{}) func(bus.KeyValue) bus.KeyValue {
	return func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv.Legacy(), unreadCopyKV{KeyValue: kv.WatchHandle(), release: release}, kv.Streams())
	}
}

type undecidedPod struct {
	*receiverRig
	interests    *store.Registry
	sessions     *session.SessionRegistry
	release      map[string]func()
	handler      durableHandler
	deliveryLogs *cmdtest.LockedBuffer
	ahead        atomic.Int64
}

func newUndecidedPod(t *testing.T, uri, instance string) *undecidedPod {
	t.Helper()
	var deliver atomic.Pointer[durableHandler]
	timing := testReceiveTiming()
	timing.settleCap = 500 * time.Millisecond
	pod := &undecidedPod{}
	pod.receiverRig = newReceiverRig(t, uri, undecidedMachine, instance, func(ctx context.Context, msg *natsgo.Msg) { (*deliver.Load())(ctx, msg) }, timing, patientLeaseTiming())
	pod.lease.now = clocktest.New(time.Now()).Now
	harness := newListenerDeliveryHarnessOn(t, pod.client)
	putWakeFollower(t, harness, undecidedFollower, followedTeamTopic, true)

	interestsHeld, releaseInterests := newRelease(t)
	sessionsHeld, releaseSessions := newRelease(t)
	pod.release = map[string]func(){"interest": releaseInterests, "session": releaseSessions}
	var err error
	pod.interests, err = store.Open(t.Context(), pod.client.Conn, store.WithReplicas(1), store.WithBucketWrap(unreadUntil(interestsHeld)),
		store.WithInterestScanIdleTimeout(time.Hour), store.WithInterestStaleBound(time.Millisecond))
	if err != nil {
		t.Fatalf("open %s's interest copy: %v", instance, err)
	}
	t.Cleanup(pod.interests.StopWatch)
	pod.sessions, err = session.OpenSessionRegistry(t.Context(), pod.client.Conn, session.WithSessionReplicas(1), session.WithSessionBucketWrap(unreadUntil(sessionsHeld)),
		session.WithSessionScanIdleTimeout(time.Hour), session.WithSessionStaleBound(time.Millisecond))
	if err != nil {
		t.Fatalf("open %s's session copy: %v", instance, err)
	}
	t.Cleanup(pod.sessions.StopWatch)

	config := harness.config
	config.registry, config.sessions = pod.interests, pod.sessions
	config.now = func() time.Time { return time.Now().Add(time.Duration(pod.ahead.Load())) }
	config.undecided = newUndecidedMessages(&firstReadiness{})
	pod.receiver.undecided = config.undecided
	pod.handler, pod.deliveryLogs = jetStreamDeliveryHandler(wireTestRoleForwarder(t, config)), harness.logs
	deliver.Store(&pod.handler)
	return pod
}

func (pod *undecidedPod) read(t *testing.T, copyName string) {
	t.Helper()
	servable := pod.interests.Servable
	if copyName == "session" {
		servable = pod.sessions.Servable
	}
	if servable() == nil {
		t.Fatalf("control: the %s copy counts as read before its release", copyName)
	}
	pod.release[copyName]()
	testwait.Eventually(t, "the "+copyName+" copy to complete a usable read", func() bool { return servable() == nil })
}

func (pod *undecidedPod) start(t *testing.T) {
	t.Helper()
	pod.lease.Start(context.Background(), pod.receiver.receiveUp)
	pod.receiver.Start(nil)
	pod.awaitState(t, receiveActive, 10*time.Second)
}

func (pod *undecidedPod) publish(t *testing.T, topic, key string) uint64 {
	t.Helper()
	stored, err := pod.client.JS().Publish(topic, marshalListenerEnvelope(t, listenerTestEnvelope(topic, key)), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("publish on %s: %v", topic, err)
	}
	return stored.Sequence
}

func (pod *undecidedPod) hand(t *testing.T, acks *ackWatch, sub *natsgo.Subscription, topic string, sequence, delivered uint64) ackRecord {
	t.Helper()
	msg := ackedDelivery(sub, undecidedHanded, sequence, delivered)
	msg.Subject = topic
	msg.Data = marshalListenerEnvelope(t, listenerTestEnvelope(topic, fmt.Sprintf("handed-%d", sequence)))
	pod.handler(context.Background(), msg)
	return acks.answer(t, undecidedHanded, sequence, delivered)
}

func (pod *undecidedPod) answerAfterTheStop(t *testing.T, acks *ackWatch, sequence uint64) ackRecord {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the next pod's answer to stream sequence %d", sequence), func() (ackRecord, bool) {
		for _, answer := range acks.of(pod.consumer, sequence) {
			if answer.answer != string(natsserver.AckProgress) && !answer.waited(handBackDelay) {
				return answer, true
			}
		}
		return ackRecord{}, false
	})
}

func heldUntilTheStop(ctx context.Context, msg *natsgo.Msg) {
	<-ctx.Done()
	deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.retryAfter(durableRetryDelay)
}

func leftOutstanding(t *testing.T, uri string, handle durableHandler, topics ...string) []uint64 {
	t.Helper()
	before := startReceiverRigOnHeldLeaseClock(t, uri, undecidedMachine, "pod-before", handle, testReceiveTiming(), patientLeaseTiming())
	before.awaitState(t, receiveActive, 10*time.Second)
	sequences := make([]uint64, len(topics))
	for i, topic := range topics {
		stored, err := before.client.JS().Publish(topic, marshalListenerEnvelope(t, listenerTestEnvelope(topic, fmt.Sprintf("outstanding-%d", i))), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("publish on %s: %v", topic, err)
		}
		sequences[i] = stored.Sequence
	}
	awaitDurable(t, before.client, before.consumer, "the first pod to hold every message the server hands out at once", func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == min(len(topics), 256)
	})
	stopReceiver(before)
	return sequences
}

func (pod *undecidedPod) requireDecidedAtOnce(t *testing.T, acks *ackWatch, what, topic, key string) {
	t.Helper()
	sequence := pod.publish(t, topic, key)
	if answer := acks.answer(t, pod.consumer, sequence, 1); !answer.acknowledged() {
		t.Fatalf("%s was answered %s, want it decided at its first delivery", what, answer)
	}
}

func TestAFollowedMessageWaitsForTheCopiesThatDecideIt(t *testing.T) {
	t.Parallel()
	for unread, read := range map[string]string{"interest": "session", "session": "interest"} {
		t.Run("the "+unread+" copy unread", func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			acks := watchAcks(t, uri)
			pod := newUndecidedPod(t, uri, "pod-a")
			pod.read(t, read)
			pod.start(t)
			wakes := subscribeWakes(t, pod.client.Conn)

			sequence := pod.publish(t, followedTeamTopic, "followed-while-unread")
			first := acks.answer(t, pod.consumer, sequence, 1)
			if !first.waited(30 * time.Second) {
				t.Fatalf("the followed message was answered %s, want it sent back for 30s", first)
			}
			pod.requireDecidedAtOnce(t, acks, "an agent message", contracts.LegacyAgentSubject("ses_undecided_absent"), "agent-while-unread")
			if stored := storedWakeCount(t, pod.client); stored != 1 {
				t.Fatalf("%d wakes stored, want the absent agent session's alone", stored)
			}
			requireFollowedWakes(t, heardFollowedWakes(t, pod.client.Conn, wakes), followedTeamTopic)

			pod.read(t, unread)
			acks.redeliverNow(t, first)
			if second := acks.answer(t, pod.consumer, sequence, 2); !second.acknowledged() {
				t.Fatalf("the followed message was answered %s once both copies were read, want it decided", second)
			}
			requireFollowedWakes(t, heardFollowedWakes(t, pod.client.Conn, wakes), followedTeamTopic, undecidedFollower)
		})
	}

	t.Run("the wait grows to five minutes and the last delivery is logged", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "session")
		waits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute}
		for delivered := uint64(1); delivered < 20; delivered++ {
			want := waits[min(int(delivered), len(waits))-1]
			if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, delivered); !answer.waited(want) {
				t.Fatalf("delivery %d was answered %s, want it sent back for %s", delivered, answer, want)
			}
		}
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, 20); !answer.acknowledged() {
			t.Fatalf("the last delivery was answered %s, want an acknowledgement", answer)
		}
		lines := linesIn(pod.deliveryLogs.String(), undecidedLastWarn, map[string]any{"level": "WARN", "topic": followedTeamTopic, "stream_seq": float64(7)})
		if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), "interest copy") {
			t.Fatalf("the last delivery logged %v, want one WARN that names the unread copy", lines)
		}
	})

	t.Run("a message past 20 deliveries waits for the copies of a new term and is decided once", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "session")
		pod.start(t)
		wakes := subscribeWakes(t, pod.client.Conn)
		for _, delivered := range []uint64{20, 25, 199} {
			if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, delivered); !answer.waited(30 * time.Second) {
				t.Fatalf("delivery %d in a new term whose interest copy is unread was answered %s, want it sent back for 30s", delivered, answer)
			}
		}
		requireFollowedWakes(t, heardFollowedWakes(t, pod.client.Conn, wakes), followedTeamTopic)
		if lines := linesIn(pod.deliveryLogs.String(), undecidedLastWarn, nil); len(lines) != 0 {
			t.Fatalf("the new term logged %v, want no last try", lines)
		}
		pod.read(t, "interest")
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, 26); !answer.acknowledged() {
			t.Fatalf("delivery 26 was answered %s once both copies were read, want it decided", answer)
		}
		requireFollowedWakes(t, heardFollowedWakes(t, pod.client.Conn, wakes), followedTeamTopic, undecidedFollower)
	})

	t.Run("a term five minutes old ends an undecided message at its 20th delivery", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "session")
		pod.start(t)
		pod.ahead.Store(int64(undecidedDelayMax))
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, 19); !answer.waited(5 * time.Minute) {
			t.Fatalf("delivery 19 was answered %s, want it sent back for 5m", answer)
		}
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 7, 20); !answer.acknowledged() {
			t.Fatalf("delivery 20 was answered %s, want an acknowledgement", answer)
		}
		if lines := linesIn(pod.deliveryLogs.String(), undecidedLastWarn, map[string]any{"level": "WARN", "stream_seq": float64(7)}); len(lines) != 1 {
			t.Fatalf("the last try logged %v, want one WARN", lines)
		}
	})

	t.Run("a message above the limit is acknowledged and counted each minute", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "session")
		for sequence := uint64(1); sequence <= 128; sequence++ {
			if answer := pod.hand(t, acks, sub, followedTeamTopic, sequence, 1); !answer.waited(30 * time.Second) {
				t.Fatalf("message %d of 128 was answered %s, want it sent back for 30s", sequence, answer)
			}
		}
		requireCounted := func(when string, want ...float64) {
			t.Helper()
			var got []float64
			for _, line := range linesIn(pod.deliveryLogs.String(), undecidedLimitWarn, map[string]any{"level": "WARN"}) {
				count, _ := line["messages"].(float64)
				got = append(got, count)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%s the WARN lines count %v messages, want %v", when, got, want)
			}
		}
		above := func(sequence, delivered uint64) {
			t.Helper()
			if answer := pod.hand(t, acks, sub, followedTeamTopic, sequence, delivered); !answer.acknowledged() {
				t.Fatalf("delivery %d of message %d, above the limit, was answered %s, want an acknowledgement", delivered, sequence, answer)
			}
		}
		above(129, 1)
		above(130, 1)
		above(131, 2)
		requireCounted("within the first minute", 1)
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 5, 2); !answer.waited(time.Minute) {
			t.Fatalf("a waiting message that came back at the limit was answered %s, want it sent back for 1m", answer)
		}
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 5, 20); !answer.acknowledged() {
			t.Fatalf("the last delivery of a waiting message was answered %s, want an acknowledgement", answer)
		}
		for i, report := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("infra")} {
			if answer := pod.hand(t, acks, sub, report, 141+uint64(i), 1); !answer.acknowledged() {
				t.Fatalf("with 127 messages waiting, the listener's own wake report on %s was answered %s, want an acknowledgement", report, answer)
			}
		}
		if answer := pod.hand(t, acks, sub, followedTeamTopic, 140, 1); !answer.waited(30 * time.Second) {
			t.Fatalf("with 127 messages waiting, a new message was answered %s, want it sent back for 30s", answer)
		}
		pod.ahead.Store(int64(time.Minute))
		above(132, 1)
		requireCounted("a minute later", 1, 3)
		above(133, 1)
		pod.read(t, "interest")
		above(134, 1)
		requireCounted("once both copies were read", 1, 3, 1)
	})

	t.Run("a restart keeps the limit, and an agent message is decided at once before and after it", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks := watchAcks(t, uri)
		before := newUndecidedPod(t, uri, "pod-before")
		before.read(t, "session")
		before.start(t)
		sequences := make([]uint64, 130)
		for i := range sequences {
			sequences[i] = before.publish(t, followedTeamTopic, fmt.Sprintf("before-%d", i))
		}
		for i, sequence := range sequences {
			answer := acks.answer(t, before.consumer, sequence, 1)
			if i < 128 && !answer.waited(30*time.Second) || i >= 128 && !answer.acknowledged() {
				t.Fatalf("followed message %d was answered %s, want the first 128 sent back for 30s and the rest acknowledged", i+1, answer)
			}
		}
		before.requireDecidedAtOnce(t, acks, "an agent message before the restart", contracts.LegacyAgentSubject("ses_undecided_absent"), "agent-before")
		if wakes := storedWakeCount(t, before.client); wakes != 1 {
			t.Errorf("%d wakes stored before the restart, want the one of the agent message", wakes)
		}
		stored, err := before.client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read the stream before the restart: %v", err)
		}
		awaitDurable(t, before.client, before.consumer, "the 128 waiting messages alone to stay outstanding", func(info *natsgo.ConsumerInfo) bool {
			return info.Delivered.Stream >= stored.State.LastSeq && info.NumAckPending == 128
		})

		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		before.receiver.Stop(stopCtx)
		after := newUndecidedPod(t, uri, "pod-after")
		after.read(t, "session")
		after.start(t)
		for i := range 130 {
			after.requireDecidedAtOnce(t, acks, "a followed message above the limit after the restart", followedTeamTopic, fmt.Sprintf("after-%d", i))
		}
		after.requireDecidedAtOnce(t, acks, "an agent message after the restart", contracts.LegacyAgentSubject("ses_undecided_absent"), "agent-after")
		if wakes := storedWakeCount(t, after.client); wakes != 2 {
			t.Errorf("%d wakes stored after the restart, want one more for its agent message", wakes)
		}

		after.ahead.Store(int64(4 * time.Minute))
		after.requireDecidedAtOnce(t, acks, "a followed message four minutes into the term", followedTeamTopic, "after-four-minutes")
		after.ahead.Store(int64(6 * time.Minute))
		late := after.publish(t, followedTeamTopic, "after-six-minutes")
		if answer := acks.answer(t, after.consumer, late, 1); !answer.waited(30 * time.Second) {
			t.Fatalf("a followed message six minutes into a term in which nothing came back was answered %s, want it sent back for 30s", answer)
		}
		acks.redeliverNow(t, acks.answer(t, after.consumer, sequences[0], 1))
		if answer := acks.answer(t, after.consumer, sequences[0], 2); !answer.waited(time.Minute) {
			t.Fatalf("a message that waited over the restart was answered %s, want it sent back for 1m", answer)
		}
	})

	t.Run("a term that starts with a full durable lets 128 wait and decides the rest", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks := watchAcks(t, uri)
		agent := contracts.LegacyAgentSubject("ses_undecided_absent")
		held := leftOutstanding(t, uri, heldUntilTheStop, append(slices.Repeat([]string{followedTeamTopic}, 256), agent)...)
		pod := newUndecidedPod(t, uri, "pod-after")
		pod.read(t, "session")
		pod.start(t)
		decided, waiting := 0, 0
		for _, sequence := range held[:256] {
			if pod.answerAfterTheStop(t, acks, sequence).acknowledged() {
				decided++
			} else {
				waiting++
			}
		}
		if decided != 128 || waiting != 128 {
			t.Errorf("of the 256 followed messages %d were decided and %d sent back, want 128 of each", decided, waiting)
		}
		if answer := pod.answerAfterTheStop(t, acks, held[256]); !answer.acknowledged() || answer.delivered != 1 {
			t.Fatalf("the agent message behind the full durable was answered %s, want it decided at its first delivery", answer)
		}
	})

	t.Run("followed messages that come back wait while agent messages are still outstanding", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks := watchAcks(t, uri)
		agent := contracts.LegacyAgentSubject("ses_undecided_absent")
		held := leftOutstanding(t, uri, heldUntilTheStop, append(slices.Repeat([]string{followedTeamTopic}, 100), slices.Repeat([]string{agent}, 100)...)...)
		pod := newUndecidedPod(t, uri, "pod-after")
		pod.read(t, "session")
		pod.start(t)
		for i, sequence := range held[:100] {
			if answer := pod.answerAfterTheStop(t, acks, sequence); answer.acknowledged() {
				t.Fatalf("followed message %d of the 100 that came back was answered %s with fewer than 128 waiting, want it sent back", i+1, answer)
			}
		}
	})

	for _, row := range []struct {
		name   string
		topics []string
		wakes  int
	}{
		{name: "128 agent messages", topics: slices.Repeat([]string{contracts.LegacyAgentSubject("ses_undecided_absent")}, 128), wakes: 128},
		{name: "128 wake reports", topics: slices.Repeat([]string{bus.LegionWakeTopic, contracts.LegionWakeSubject("infra")}, 64), wakes: 64},
	} {
		t.Run("a term that starts with "+row.name+" lets a followed message wait once they are finished", func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			acks := watchAcks(t, uri)
			held := leftOutstanding(t, uri, heldUntilTheStop, row.topics...)
			pod := newUndecidedPod(t, uri, "pod-after")
			pod.read(t, "session")
			pod.start(t)
			for _, sequence := range held {
				if answer := pod.answerAfterTheStop(t, acks, sequence); !answer.acknowledged() {
					t.Fatalf("message %d of the %s was answered %s, want it finished", sequence, row.name, answer)
				}
			}
			if wakes := storedWakeCount(t, pod.client); wakes != row.wakes {
				t.Fatalf("%d wakes stored once the %s were finished, want %d", wakes, row.name, row.wakes)
			}
			sequence := pod.publish(t, followedTeamTopic, "after-the-outstanding")
			if answer := acks.answer(t, pod.consumer, sequence, 1); !answer.waited(30 * time.Second) {
				t.Fatalf("the followed message was answered %s once the %s were finished, want it sent back for 30s", answer, row.name)
			}
		})
	}

	t.Run("each message the term started with gives up one place and a later message none", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		agent := contracts.LegacyAgentSubject("ses_undecided_absent")
		held := leftOutstanding(t, uri, func(ctx context.Context, msg *natsgo.Msg) {
			if msg.Subject != followedTeamTopic {
				heldUntilTheStop(ctx, msg)
				return
			}
			if err := msg.NakWithDelay(time.Minute); err != nil {
				t.Errorf("send a followed message back: %v", err)
			}
		}, append(slices.Repeat([]string{followedTeamTopic}, 128), agent, listenerwire.LegionHandoffSubject("infra", "ses-undecided"))...)
		pod := newUndecidedPod(t, uri, "pod-after")
		pod.read(t, "session")
		pod.start(t)
		for _, sequence := range held[128:] {
			if answer := pod.answerAfterTheStop(t, acks, sequence); !answer.acknowledged() {
				t.Fatalf("message %d was answered %s, want it finished", sequence, answer)
			}
		}

		for delivered := uint64(3); delivered <= 5; delivered++ {
			pod.hand(t, acks, sub, agent, held[128], delivered)
		}
		pod.requireDecidedAtOnce(t, acks, "a followed message after an agent message the term started with came back again", followedTeamTopic, "after-the-same-agent-message")

		later := pod.publish(t, agent, "agent-after-the-start")
		if answer := acks.answer(t, pod.consumer, later, 1); !answer.acknowledged() {
			t.Fatalf("an agent message of this term was answered %s, want it decided at its first delivery", answer)
		}
		for delivered := uint64(2); delivered <= 4; delivered++ {
			pod.hand(t, acks, sub, agent, later, delivered)
		}
		pod.requireDecidedAtOnce(t, acks, "a followed message after an agent message of this term came back", followedTeamTopic, "after-the-later-agent-message")
		if answer := pod.hand(t, acks, sub, followedTeamTopic, later+1000, 2); !answer.acknowledged() {
			t.Fatalf("a followed message of this term that never waited came back and was answered %s, want an acknowledgement", answer)
		}
		pod.hand(t, acks, sub, agent, held[0], 1)
		pod.requireDecidedAtOnce(t, acks, "a followed message after a first delivery", followedTeamTopic, "after-a-first-delivery")

		if answer := pod.hand(t, acks, sub, followedTeamTopic, held[0], durableMaxDeliver); !answer.acknowledged() {
			t.Fatalf("the last delivery of a message the term started with was answered %s, want an acknowledgement", answer)
		}
		waiting := pod.publish(t, followedTeamTopic, "in-the-place-that-came-free")
		if answer := acks.answer(t, pod.consumer, waiting, 1); !answer.waited(30 * time.Second) {
			t.Fatalf("with 127 of the term's first messages left, a followed message was answered %s, want it sent back for 30s", answer)
		}
		if answer := pod.hand(t, acks, sub, followedTeamTopic, waiting, 2); !answer.waited(time.Minute) {
			t.Fatalf("the message that took the free place came back and was answered %s, want it sent back for 1m", answer)
		}
		pod.requireDecidedAtOnce(t, acks, "a followed message with every place taken", followedTeamTopic, "with-every-place-taken")
	})

	t.Run("a pod that starts a new term counts what it sent back once", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		held := leftOutstanding(t, uri, heldUntilTheStop, slices.Repeat([]string{followedTeamTopic}, 128)...)
		pod := newUndecidedPod(t, uri, "pod-after")
		pod.read(t, "session")
		pod.start(t)
		for _, sequence := range held {
			if answer := pod.answerAfterTheStop(t, acks, sequence); answer.acknowledged() {
				t.Fatalf("message %d of the 128 the first term started with was answered %s, want it sent back", sequence, answer)
			}
		}
		first := pod.term()
		pod.receiver.leaveDurable(first)
		testwait.Until(t, "the pod to receive in a new term", func() (receiveState, bool) {
			term := pod.term()
			return pod.receiver.report().State, term != nil && term != first
		})
		if answer := pod.hand(t, acks, sub, followedTeamTopic, held[0], durableMaxDeliver); !answer.acknowledged() {
			t.Fatalf("the last delivery of a message that waited over the terms was answered %s, want an acknowledgement", answer)
		}
		sequence := pod.publish(t, followedTeamTopic, "in-the-new-term")
		if answer := acks.answer(t, pod.consumer, sequence, 1); !answer.waited(30 * time.Second) {
			t.Fatalf("with 127 messages left from the first term, a followed message was answered %s, want it sent back for 30s", answer)
		}
	})

	t.Run("copies that were read once decide while they refill", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks := watchAcks(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "interest")
		pod.read(t, "session")
		pod.start(t)
		wakes := subscribeWakes(t, pod.client.Conn)
		pod.requireDecidedAtOnce(t, acks, "a message nobody follows", "notifications.team.undecided-unfollowed", "before-the-refill")

		pod.interests.Disconnected()
		pod.sessions.Disconnected()
		testwait.Eventually(t, "both copies to read as refilling", func() bool {
			return pod.interests.Servable() != nil && pod.sessions.Servable() != nil
		})
		pod.requireDecidedAtOnce(t, acks, "a followed message during the refill", followedTeamTopic, "during-the-refill")
		requireFollowedWakes(t, heardFollowedWakes(t, pod.client.Conn, wakes), followedTeamTopic, undecidedFollower)
	})
}
