package main

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	privateLaneEvent = "private.PRIV." + privEvent
	issueKeyWild     = "notifications.dispatch.issue.*.comment.created"
	issueKeyWildElse = "notifications.dispatch.issue.*.comment.deleted"
)

func requireNothingInPublic(t *testing.T, harness listenerDeliveryHarness, handle func()) {
	t.Helper()
	public, err := harness.client.Conn.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe to every public subject: %v", err)
	}
	defer func() { _ = public.Unsubscribe() }()
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the public subscription: %v", err)
	}
	handle()
	const marker = "notifications.team.after-the-private-event"
	if err := harness.client.Conn.Publish(marker, nil); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	if heard, err := public.NextMsgWithContext(testwait.Context(t)); err != nil || heard.Subject != marker {
		t.Fatalf("the listener published %+v (%v) for a private event, want nothing before the marker", heard, err)
	}
}

func storeOnSubject(t *testing.T, harness listenerDeliveryHarness, subject string, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store an event on %s: %v", subject, err)
	}
	return ack.Sequence
}

func TestAPrivateEventWakesItsFollowersOnItsProjectsSubjectAlone(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const stopped, gone, author = "ses_stopped_private_follower", "ses_gone_private_follower", "ses_private_author"
	putWakeFollower(t, harness, stopped, "notifications.dispatch.issue.PRIV.PRIV-1.>", true)
	putWakeFollower(t, harness, "ses_stopped_legacy_follower", "notifications.dispatch.issue.PRIV-1.>", true)
	putWakeFollower(t, harness, author, issueWild, true)
	putWakeFollower(t, harness, "ses_stopped_elsewhere", "notifications.dispatch.issue.PRIV.PRIV-2.>", true)
	putWakeFollower(t, harness, gone, issueWild, false)
	putWakeFollower(t, harness, "ses_stopped_key_wildcard", issueKeyWild, true)
	putWakeFollower(t, harness, "ses_gone_key_wildcard", issueKeyWild, false)
	putWakeFollower(t, harness, "ses_stopped_other_type", issueKeyWildElse, true)
	cfg := harness.config
	now := time.Now().Truncate(followedWakeInterval)
	cfg.now = func() time.Time { return now }
	cfg = wireTestRoleForwarder(t, cfg)
	handler := durableTestHandler(t, cfg)
	event := func(subject, key string) contracts.Envelope {
		item := listenerTestEnvelope(subject, key)
		item.SourceSession = author
		return item
	}

	stored := storeOnSubject(t, harness, privateLaneEvent, event(privateLaneEvent, "private-1"))
	requireNothingInPublic(t, harness, func() { handFollowedMessage(t, harness.client, handler, stored) })
	run := startEnvelopeDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), stopped, event(privateLaneEvent, "private-2"))
	awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
	for _, follower := range []string{stopped, "ses_stopped_legacy_follower", gone, "ses_stopped_key_wildcard", "ses_gone_key_wildcard"} {
		requireWakesOn(t, follower, everyWakeOf(t, harness.client, wakeKindFollowed, follower), "private.PRIV."+bus.LegionWakeTopic)
	}
	for _, other := range []string{author, "ses_stopped_elsewhere", "ses_stopped_other_type"} {
		requireWakesOn(t, other, everyWakeOf(t, harness.client, wakeKindFollowed, other))
	}
	requireUnsentWakes(t, harness, nil)

	reports := subscribeWakes(t, harness.client.Conn)
	handFollowedMessage(t, harness.client, handler, storeOnSubject(t, harness, privEvent, event(privEvent, "public-1")))
	heard := heardFollowedWakes(t, harness.client.Conn, reports)
	for _, follower := range []string{stopped, gone} {
		if !slices.ContainsFunc(heard, func(wake followedWakeOnWire) bool { return wake.Session == follower && wake.Topic == privEvent }) {
			t.Errorf("a public event woke %+v, want a wake of %s that names %s", heard, follower, privEvent)
		}
	}
}

func TestAFailedDeliveryOfAPrivateEventIsNotReportedInPublic(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, topic string
	}{
		{"the subject alone is private", privateLaneEvent, privEvent},
		{"the envelope's topic alone is private", followedTeamTopic, privateLaneEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			putWakeFollower(t, harness, "ses_follows_everything", ">", true)
			putWakeFollower(t, harness, "ses_refuses_the_mode", issueWild, false)
			handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
			item := listenerTestEnvelope(row.topic, "private-refused")
			item.Payload = `{"delivery":{"mode":"bogus"}}`
			stored := storeOnSubject(t, harness, row.subject, item)
			requireNothingInPublic(t, harness, func() { handFollowedMessage(t, harness.client, handler, stored) })

			if row.topic == privEvent {
				exceptions, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + privEvent)
				if err != nil {
					t.Fatalf("subscribe to the exceptions of %s: %v", privEvent, err)
				}
				if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the exception subscription: %v", err)
				}
				handler(&natsgo.Msg{Subject: privEvent, Data: marshalListenerEnvelope(t, item)})
				if _, err := exceptions.NextMsgWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("a public event with the same payload raised no exception: %v", err)
				}
			}
		})
	}
}
