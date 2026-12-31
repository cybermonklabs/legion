package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNoPrivateStreamSubjectRaisesAFollowedWake(t *testing.T) {
	t.Parallel()
	var subjects []string
	for _, pattern := range bus.PrivateStreamSubjects() {
		subject := strings.ReplaceAll(strings.TrimSuffix(pattern, ">"), "*", "ACME")
		if strings.HasSuffix(pattern, ">") {
			subject += "another-session"
		}
		subjects = append(subjects, subject)
	}
	assertOnlyPublicTopicWakesFollowers(t, subjects)
}

func TestAnEdgeListenerRaisesNoFollowedWake(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_edge", followedTeamTopic, true)
	cfg := harness.config
	if verdict, _ := durableNeedsDelivery(cfg, followedTeamTopic, 1, false); verdict != durableDeliver {
		t.Error("shared durable does not need the subject that only the stopped row follows")
	}
	cfg.edge = &edgeGrant{}
	if verdict, _ := durableNeedsDelivery(cfg, followedTeamTopic, 1, false); verdict == durableDeliver {
		t.Error("edge durable needs the subject that only the stopped row follows, want it skipped")
	}
	putWakeFollower(t, harness, "ses_owned_edge", followedTeamTopic, false)
	item := listenerTestEnvelope(followedTeamTopic, "edge-follower")
	ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the followed message: %v", err)
	}
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	handFollowedMessage(t, harness.client, handler, ack.Sequence)
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Errorf("edge listener stored %d wake reports, want none", got)
	}
}

func TestADurableSkipsFollowedMessagesAfterTheIntervalsWakeIsStored(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	putWakeFollower(t, rig.harness, "ses_already_woken", followedTeamTopic, true)
	cfg := rig.harness.config
	now := time.Now().Truncate(followedWakeInterval)
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))

	first := rig.store(t, followedTeamTopic)
	handFollowedMessage(t, rig.harness.client, handler, first)
	if got := storedWakeCount(t, rig.harness.client); got != 1 {
		t.Fatalf("the stream holds %d wake reports after the first message, want one", got)
	}
	second := rig.store(t, followedTeamTopic)
	if verdict, _ := durableNeedsDelivery(cfg, followedTeamTopic, second, false); verdict == durableDeliver {
		t.Error("the durable needs a second message after storing the wake in this interval")
	}
	now = now.Add(followedWakeInterval)
	third := rig.store(t, followedTeamTopic)
	if verdict, _ := durableNeedsDelivery(cfg, followedTeamTopic, third, false); verdict != durableDeliver {
		t.Error("the durable skips a message in the next interval before storing its wake")
	}
}

func TestADurableSkipsAPrivateSubjectFollowedByAStoppedRow(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_private", "notifications.>", true)
	const private = "notifications.legion.ACME.controller"
	if len(harness.registry.MatchStopped(private)) != 1 {
		t.Fatalf("the stopped row does not follow %s", private)
	}
	if verdict, _ := durableNeedsDelivery(harness.config, private, 1, false); verdict == durableDeliver {
		t.Errorf("the durable needs %s, want it skipped", private)
	}
	if verdict, _ := durableNeedsDelivery(harness.config, followedTeamTopic, 1, false); verdict != durableDeliver {
		t.Errorf("the durable skips %s, want a wake for the same follower", followedTeamTopic)
	}
}

func TestTheDurableAcknowledgesAPrivateProjectsWakeAndReportsNone(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const follower = "ses_stopped_on_private"
	putWakeFollower(t, harness, follower, "private.>", true)
	item := listenerTestEnvelope("private.PRIV.notifications.legion.wake", "private-wake")
	run := startEnvelopeDeliveryThrough(t, harness, jetStreamDeliveryHandler(wireTestRoleForwarder(t, harness.config)), follower, item)
	awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Errorf("the stream holds %d wake reports after a message on %s, want none", got, item.Topic)
	}
}

func TestABurstOnOneSubjectPublishesOneFollowedWakeAnInterval(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const sessionID = "ses_burst_follower"
	putWakeFollower(t, harness, sessionID, followedTeamTopic, true)
	cfg := harness.config
	const interval = 5 * time.Minute
	start := time.Now().Truncate(interval)
	now := start.Add(time.Second)
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)
	publish := func(n int) {
		t.Helper()
		item := listenerTestEnvelope(followedTeamTopic, fmt.Sprintf("burst-%d", n))
		ack, err := harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store burst message %d: %v", n, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
	}
	for i := range 3 {
		publish(i)
	}
	check := func(bucket time.Time, stored int) {
		t.Helper()
		heard := heardFollowedWakes(t, conn, reports)
		requireFollowedWakes(t, heard, followedTeamTopic, sessionID)
		want := fmt.Sprintf("legion.wake.followed.%s.%s.%d", sessionID, followedTeamTopic, bucket.Unix())
		if heard[0].Key != want {
			t.Errorf("wake key = %q, want %q", heard[0].Key, want)
		}
		if got := storedWakeCount(t, harness.client); got != stored {
			t.Errorf("the stream holds %d wakes, want %d", got, stored)
		}
	}
	check(start, 1)
	now = start.Add(interval)
	publish(3)
	check(now, 2)
}

func TestASessionStoppedAgainWithinOneIntervalIsWokenOnceMore(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_stopped_twice"
	conn, sessionClock := rig.harness.client.Conn, rig.harness.sessionClock
	known := openKnownSessionsOn(t, conn, sessionClock.Now)
	rig.deps.known = known
	cfg := rig.harness.config
	cfg.known = known
	now := time.Now().Truncate(followedWakeInterval)
	cfg.now = func() time.Time { return now }
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	reports := subscribeWakes(t, conn)
	runAndStop := func(process string) {
		t.Helper()
		registerFollowedSession(t, rig, sessionID, process, contracts.LegacyAgentSubject(sessionID), followedTeamTopic)
		awaitSessionConsumerStored(t, conn, sessionID)
		sessionClock.Advance(time.Millisecond)
		rig.deregister(t, sessionID, "")
		rig.awaitNoConsumer(t, sessionID)
		testwait.Eventually(t, "the stopped session to be gone", func() bool {
			_, state := rig.harness.sessions.Lookup(sessionID)
			return state == session.Gone
		})
		reapFollowedSession(t, rig, sessionID)
	}
	wakesOf := func(message string, needed bool, woken ...string) []followedWakeOnWire {
		t.Helper()
		item := listenerTestEnvelope(followedTeamTopic, message)
		ack, err := rig.harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store %s: %v", message, err)
		}
		if verdict, _ := durableNeedsDelivery(cfg, followedTeamTopic, ack.Sequence, false); (verdict == durableDeliver) != needed {
			t.Errorf("the durable needs %s: %t, want %t", message, !needed, needed)
		}
		handFollowedMessage(t, rig.harness.client, handler, ack.Sequence)
		heard := heardFollowedWakes(t, conn, reports)
		requireFollowedWakes(t, heard, followedTeamTopic, woken...)
		return heard
	}

	runAndStop("process-1")
	first := wakesOf("the message after the first stop", true, sessionID)
	runAndStop("process-2")
	second := wakesOf("the message after the second stop", true, sessionID)
	if first[0].Key == second[0].Key {
		t.Errorf("the wakes of two stops share the key %q", first[0].Key)
	}
	wakesOf("a later message with no stop before it", false)
	if got := storedWakeCount(t, rig.harness.client); got != 2 {
		t.Errorf("the stream holds %d wakes after two stops, want one for each", got)
	}
}

func startListenerWithoutItsWakeGrant(t *testing.T) (*testnats.Server, string, listenerDeliveryHarness) {
	t.Helper()
	server, uri := testnats.StartConfig(t, listenerGrantConfig(bus.LegionWakeTopic), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	return server, uri, newListenerDeliveryHarnessOn(t, client)
}

const followedWakeNotStored = "listener followed-topic wake not stored"

func TestAFollowedWakeTheStreamDidNotStoreSendsTheMessageBack(t *testing.T) {
	t.Parallel()
	server, uri, harness := startListenerWithoutItsWakeGrant(t)
	const sessionID = "ses_followed_grant"
	putWakeFollower(t, harness, sessionID, followedTeamTopic, true)
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	seen := make(chan *natsgo.MsgMetadata, 2)
	acks := watchAcks(t, uri)
	run := startEnvelopeDeliveryThrough(t, harness, func(_ context.Context, msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read followed delivery metadata: %v", err)
			return
		}
		handler(msg)
		seen <- meta
	}, sessionID, listenerTestEnvelope(followedTeamTopic, "followed-grant"))
	first := testwait.Receive(t, "the handler to settle its first delivery", seen)
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Errorf("the stream holds %d wake reports under the denied grant, want none", got)
	}
	info, err := harness.client.JS().ConsumerInfo(bus.Stream, run.consumer)
	if err != nil {
		t.Fatalf("read the durable after the denied publish: %v", err)
	}
	if first.NumDelivered != 1 || info.NumAckPending != 1 {
		t.Fatalf("delivery %d left %d ack pending, want delivery 1 left pending for redelivery", first.NumDelivered, info.NumAckPending)
	}
	sentBack := acks.answer(t, run.consumer, first.Sequence.Stream, 1)
	if !sentBack.waited(durableRetryDelay) {
		t.Fatalf("the handler sent %s to the denied delivery, want a NAK asking the server to wait %s", sentBack, durableRetryDelay)
	}
	if err := server.Reload(t, listenerGrantConfig()); err != nil {
		t.Fatalf("give the listener its wake grant: %v", err)
	}
	acks.redeliverNow(t, sentBack)
	second := testwait.Receive(t, "the handler to settle the redelivery", seen)
	if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
		t.Errorf("redelivery = %+v, want the second delivery of stream seq %d", second, first.Sequence.Stream)
	}
	if got := storedWakeCount(t, harness.client); got != 1 {
		t.Errorf("the stream holds %d wake reports after redelivery, want one", got)
	}
	if lines := harness.logs.Lines(followedWakeNotStored); len(lines) != 0 {
		t.Errorf("terminal warnings below the last delivery = %v, want none", lines)
	}
	awaitDurableState(t, harness.client, run.consumer, 0, first.Sequence.Stream)
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFollowedWakeNeverStoredGivesItsMessageUpAtTheLastTry(t *testing.T) {
	for _, row := range []struct {
		name string
		live bool
	}{
		{"its only follower is stopped", false},
		{"a live follower's own consumer holds the message", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "followed-wake", time.Hour)
			_, uri, harness := startListenerWithoutItsWakeGrant(t)
			const stopped, live = "ses_followed_stopped", "ses_followed_live"
			putWakeFollower(t, harness, stopped, followedTeamTopic, true)
			if row.live {
				putWakeFollower(t, harness, live, followedTeamTopic, false)
				if err := harness.sessions.Put(live, session.SessionEntry{SelfSubscribed: true, MachineID: harness.config.machineID, Delivery: session.DeliveryConsumer, Epoch: "e", ConsumerStart: 1}); err != nil {
					t.Fatalf("register %s's entry: %v", live, err)
				}
				testwait.Eventually(t, "the entry of "+live+" to be readable", func() bool {
					_, err := harness.sessions.Get(live)
					return err == nil
				})
			}
			handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
			seen := make(chan *natsgo.MsgMetadata, 1)
			acks := watchAcks(t, uri)
			item := listenerTestEnvelope(followedTeamTopic, "followed-grant")
			run := startEnvelopeDeliveryThrough(t, harness, func(_ context.Context, msg *natsgo.Msg) {
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read followed delivery metadata: %v", err)
					return
				}
				if meta.NumDelivered < consumerMaxDeliver {
					if err := msg.Nak(); err != nil {
						t.Errorf("send back an early delivery: %v", err)
					}
					return
				}
				handler(msg)
				seen <- meta
			}, stopped, item)
			last := testwait.Receive(t, "the handler to settle the last delivery", seen)
			if answer := acks.answer(t, run.consumer, last.Sequence.Stream, consumerMaxDeliver); !answer.acknowledged() {
				t.Errorf("the handler sent %s to the last delivery, want an acknowledgement", answer)
			}
			if got := durableOutcomesOf(t, lines, bus.ListenerDurable(harness.config.machineID), last.Sequence.Stream, consumerMaxDeliver); !slices.Equal(got, []string{"give_up"}) {
				t.Errorf("the lines say the last delivery ended as %v, want one give_up", got)
			}
			if got := storedWakeCount(t, harness.client); got != 0 {
				t.Errorf("the stream holds %d wake reports under the denied grant, want none", got)
			}
			if skipped, counted := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`); counted != row.live || row.live && skipped != 1 {
				t.Errorf("the message was left to %v live followers' own consumers (counted: %t), want one where a live one follows and none counted where none does", skipped, counted)
			}
			if logged := harness.logs.Lines("listener delivery failed"); len(logged) != 0 {
				t.Errorf("a delivery failed beside the wake: %v", logged)
			}
			awaitDurableState(t, harness.client, run.consumer, 0, last.Sequence.Stream)
			handler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
			warned := slices.Collect(strings.Lines(harness.logs.Lines(followedWakeNotStored)))
			if len(warned) != 2 || !strings.Contains(warned[0], `"level":"WARN"`) || !strings.Contains(warned[1], `"level":"WARN"`) {
				t.Errorf("last delivery and delivery without metadata logged %v, want one WARN for each", warned)
			}
		})
	}
}
