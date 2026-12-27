package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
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

func TestAFollowedWakeTheStreamDidNotStoreSendsTheMessageBack(t *testing.T) {
	t.Parallel()
	const warn = "listener followed-topic wake not stored"
	for _, retry := range []bool{true, false} {
		name := "last delivery without the grant"
		if retry {
			name = "grant restored on redelivery"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.StartConfig(t, listenerGrant(bus.LegionWakeTopic), []string{"-js"}, false)
			client, err := bus.ConnectOwningStream([]string{asListenerUser(t, uri)}, bus.WithReplicas(1))
			if err != nil {
				t.Fatalf("connect the listener's user: %v", err)
			}
			t.Cleanup(client.Close)
			harness := newListenerDeliveryHarnessOn(t, client)
			lifetime, stop := context.WithCancel(t.Context())
			t.Cleanup(stop)
			harness.config.wakeHolds = newWakeHolds(lifetime)
			const sessionID = "ses_followed_grant"
			putWakeFollower(t, harness, sessionID, followedTeamTopic, true)
			cfg := harness.config
			handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
			seen := make(chan *natsgo.MsgMetadata, 2)
			item := listenerTestEnvelope(followedTeamTopic, "followed-grant")
			run := startEnvelopeDeliveryThrough(t, harness, func(msg *natsgo.Msg) {
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read followed delivery metadata: %v", err)
					return
				}
				if !retry && meta.NumDelivered < consumerMaxDeliver {
					if err := msg.Nak(); err != nil {
						t.Errorf("send back an early delivery: %v", err)
					}
					return
				}
				handler(msg)
				seen <- meta
			}, sessionID, item)
			first := testwait.Receive(t, "the handler to settle its first delivery", seen)
			if got := storedWakeCount(t, client); got != 0 {
				t.Errorf("the stream holds %d wake reports under the denied grant, want none", got)
			}
			if retry {
				info, err := client.JS().ConsumerInfo(bus.Stream, run.consumer)
				if err != nil {
					t.Fatalf("read the durable after the denied publish: %v", err)
				}
				if first.NumDelivered != 1 || info.NumAckPending != 1 {
					t.Fatalf("delivery %d left %d ack pending, want delivery 1 left pending for redelivery", first.NumDelivered, info.NumAckPending)
				}
				if err := server.Reload(t, listenerGrant()); err != nil {
					t.Fatalf("give the listener its wake grant: %v", err)
				}
				second := testwait.Receive(t, "the handler to settle the redelivery", seen)
				if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
					t.Errorf("redelivery = %+v, want the second delivery of stream seq %d", second, first.Sequence.Stream)
				}
				if got := storedWakeCount(t, client); got != 1 {
					t.Errorf("the stream holds %d wake reports after redelivery, want one", got)
				}
				if lines := harness.logs.Lines(warn); len(lines) != 0 {
					t.Errorf("terminal warnings below the last delivery = %v, want none", lines)
				}
			} else {
				if first.NumDelivered != consumerMaxDeliver {
					t.Fatalf("the handler took delivery %d, want the stream's last delivery, %d", first.NumDelivered, consumerMaxDeliver)
				}
				held := testwait.Until(t, "the listener to hold the stream's last delivery", func() (string, bool) {
					lines := harness.logs.Lines(heldWakeLine)
					return lines, strings.Contains(lines, fmt.Sprintf(`"delivered":%d`, consumerMaxDeliver))
				})
				if lines := harness.logs.Lines(warn); lines != "" {
					t.Errorf("the held delivery logged %q, want no loss while the listener holds it; held: %s", lines, held)
				}
				stop()
				lines := testwait.Until(t, "the stopping listener's last attempt at the wake", func() ([]string, bool) {
					lines := slices.Collect(strings.Lines(harness.logs.Lines(warn)))
					return lines, len(lines) > 0
				})
				if len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) {
					t.Errorf("the stopping listener logged %v, want one WARN at delivery %d", lines, consumerMaxDeliver)
				}
				info, err := client.JS().ConsumerInfo(bus.Stream, run.consumer)
				if err != nil {
					t.Fatalf("read the durable after the last attempt: %v", err)
				}
				if info.NumAckPending != 1 || info.AckFloor.Stream >= first.Sequence.Stream {
					t.Errorf("the durable holds %d pending ack with ack floor %d, want delivery %d of stream sequence %d left unsettled",
						info.NumAckPending, info.AckFloor.Stream, consumerMaxDeliver, first.Sequence.Stream)
				}
				handler(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				if lines := slices.Collect(strings.Lines(harness.logs.Lines(warn))); len(lines) != 2 || !strings.Contains(lines[1], `"level":"WARN"`) {
					t.Errorf("the last attempt and the delivery without metadata logged %v, want one WARN for each", lines)
				}
				return
			}
			awaitDurableState(t, client, run.consumer, 0, first.Sequence.Stream)
		})
	}
}
