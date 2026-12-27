package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func (pod *undecidedPod) hand(t *testing.T, acks *ackWatch, sub *natsgo.Subscription, sequence, delivered uint64) ackRecord {
	t.Helper()
	msg := ackedDelivery(sub, undecidedHanded, sequence, delivered)
	msg.Subject = followedTeamTopic
	msg.Data = marshalListenerEnvelope(t, listenerTestEnvelope(followedTeamTopic, fmt.Sprintf("handed-%d", sequence)))
	pod.handler(context.Background(), msg)
	return acks.answer(t, undecidedHanded, sequence, delivered)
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
			if answer := pod.hand(t, acks, sub, 7, delivered); !answer.waited(want) {
				t.Fatalf("delivery %d was answered %s, want it sent back for %s", delivered, answer, want)
			}
		}
		if answer := pod.hand(t, acks, sub, 7, 20); !answer.acknowledged() {
			t.Fatalf("the last delivery was answered %s, want an acknowledgement", answer)
		}
		lines := linesIn(pod.deliveryLogs.String(), undecidedLastWarn, map[string]any{"level": "WARN", "topic": followedTeamTopic, "stream_seq": float64(7)})
		if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), "interest copy") {
			t.Fatalf("the last delivery logged %v, want one WARN that names the unread copy", lines)
		}
	})

	t.Run("a message above the limit is acknowledged and counted each minute", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		acks, sub := watchAcks(t, uri), ackBoundSubscription(t, uri)
		pod := newUndecidedPod(t, uri, "pod-a")
		pod.read(t, "session")
		for sequence := uint64(1); sequence <= 128; sequence++ {
			if answer := pod.hand(t, acks, sub, sequence, 1); !answer.waited(30 * time.Second) {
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
		above := func(sequence uint64) {
			t.Helper()
			if answer := pod.hand(t, acks, sub, sequence, 1); !answer.acknowledged() {
				t.Fatalf("message %d, above the limit, was answered %s, want an acknowledgement", sequence, answer)
			}
		}
		above(129)
		above(130)
		above(131)
		requireCounted("within the first minute", 1)
		if answer := pod.hand(t, acks, sub, 5, 2); !answer.waited(time.Minute) {
			t.Fatalf("a waiting message that came back at the limit was answered %s, want it sent back for 1m", answer)
		}
		pod.ahead.Store(int64(time.Minute))
		above(132)
		requireCounted("a minute later", 1, 3)
		above(133)
		pod.read(t, "interest")
		above(134)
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
		acks.redeliverNow(t, acks.answer(t, after.consumer, sequences[0], 1))
		if answer := acks.answer(t, after.consumer, sequences[0], 2); !answer.waited(time.Minute) {
			t.Fatalf("a message that waited over the restart was answered %s, want it sent back for 1m", answer)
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
