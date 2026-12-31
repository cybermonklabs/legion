package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/alonetest"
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
	rig := newPrivateWakeRig(t, "PRIV")
	harness := rig.harness
	const stopped, gone, author = "ses_stopped_private_follower", "ses_gone_private_follower", "ses_private_author"
	const legacy, keyWild, goneKeyWild = "ses_stopped_legacy_follower", "ses_stopped_key_wildcard", "ses_gone_key_wildcard"
	const elsewhere, otherType = "ses_stopped_elsewhere", "ses_stopped_other_type"
	for _, sessionID := range []string{stopped, gone, author, legacy, keyWild, goneKeyWild, elsewhere, otherType} {
		rig.agentOf(t, sessionID, "priv")
		registerScoped(t, rig.known, "of-priv", []string{"PRIV"}, sessionID)
	}
	putWakeFollower(t, harness, stopped, "notifications.dispatch.issue.PRIV.PRIV-1.>", true)
	putWakeFollower(t, harness, legacy, "notifications.dispatch.issue.PRIV-1.>", true)
	putWakeFollower(t, harness, author, issueWild, true)
	putWakeFollower(t, harness, elsewhere, "notifications.dispatch.issue.PRIV.PRIV-2.>", true)
	putWakeFollower(t, harness, gone, issueWild, false)
	putWakeFollower(t, harness, keyWild, issueKeyWild, true)
	putWakeFollower(t, harness, goneKeyWild, issueKeyWild, false)
	putWakeFollower(t, harness, otherType, issueKeyWildElse, true)
	event := func(subject, key string) contracts.Envelope {
		item := listenerTestEnvelope(subject, key)
		item.SourceSession = author
		return item
	}

	stored := storeOnSubject(t, harness, privateLaneEvent, event(privateLaneEvent, "private-1"))
	message, err := harness.client.JS().GetMsg(bus.Stream, stored)
	if err != nil {
		t.Fatalf("read the private event: %v", err)
	}
	cfg := wireTestRoleForwarder(t, rig.cfg())
	cfg.now = func() time.Time { return message.Time }
	handler := durableTestHandler(t, cfg)
	requireNothingInPublic(t, harness, func() { handFollowedMessage(t, harness.client, handler, stored) })
	const durable = "listener-private-lane"
	startDurable(t, harness, jetStreamDeliveryHandler(cfg), durable, privateLaneEvent)
	awaitDurableState(t, harness.client, durable, 0, stored)
	for _, follower := range []string{stopped, legacy, gone, keyWild, goneKeyWild} {
		requireWakesOn(t, follower, everyWakeOf(t, harness.client, wakeKindFollowed, follower), "private.PRIV."+bus.LegionWakeTopic)
	}
	for _, other := range []string{author, elsewhere, otherType} {
		requireWakesOn(t, other, everyWakeOf(t, harness.client, wakeKindFollowed, other))
	}
	requireUnsentWakes(t, harness, nil)

	rig.list.recordRead(nil, "", rig.list.now())
	reports := subscribeWakes(t, harness.client.Conn)
	handFollowedMessage(t, harness.client, handler, storeOnSubject(t, harness, privEvent, event(privEvent, "public-1")))
	heard := heardFollowedWakes(t, harness.client.Conn, reports)
	for _, follower := range []string{stopped, gone} {
		if !slices.ContainsFunc(heard, func(wake followedWakeOnWire) bool { return wake.Session == follower && wake.Topic == privEvent }) {
			t.Errorf("an event of the project once it is public woke %+v, want a wake of %s that names %s", heard, follower, privEvent)
		}
	}
}

const (
	privateWakeAllocsChildEnv = "ENVOY_TEST_PRIVATE_WAKE_ALLOCS_CHILD"
	privateWakeFollowers      = 64
	privateWakeEventFields    = 200
)

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func TestAPrivateEventIsDecodedOnceForAllItsStoppedFollowers(t *testing.T) {
	if !alonetest.Child(privateWakeAllocsChildEnv) {
		alonetest.Run(t, privateWakeAllocsChildEnv, 1)
		return
	}
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_alone", "notifications.dispatch.issue.PRIV.PRIV-1.>", true)
	for i := range privateWakeFollowers {
		putWakeFollower(t, harness, fmt.Sprintf("ses_stopped_among_%d", i), "notifications.dispatch.issue.PRIV.PRIV-2.>", true)
	}
	cfg := harness.config
	now := time.Now()
	cfg.now = func() time.Time { return now }
	// The wakes' own list is unset, so each follower is refused by what it may read, which stores nothing.
	cfg.known, cfg.private = openKnownSessionsOn(t, harness.client.Conn, time.Now), privateList(harness, "PRIV")
	allocations := func(issue string, fields int) float64 {
		body := make(map[string]int, fields)
		for i := range fields {
			body[fmt.Sprintf("field_%d", i)] = i
		}
		event := issueEvent("PRIV", "comment.created", body)
		event.IssueKey = &issue
		subject := "notifications.dispatch.issue.PRIV." + issue + ".comment.created"
		item := listenerTestEnvelope(subject, subject)
		item.Source, item.Payload = "dispatch", payloadJSON(t, event)
		message := deliveryMessage{frame: checkedStoredFrame(t, subject, marshalListenerEnvelope(t, item)), mode: coreDelivery, subject: subject}
		return testing.AllocsPerRun(10, func() {
			if end := reportFollowedWakes(cfg, message, item, nil, ""); end != followedWakesSettled {
				t.Fatalf("the wakes of %s ended %d, want each follower refused", subject, end)
			}
		})
	}
	decoding := func(issue string) float64 {
		return allocations(issue, privateWakeEventFields) - allocations(issue, 0)
	}
	one, all := decoding("PRIV-1"), decoding("PRIV-2")
	alonetest.Measured(t, "%d fields of an event cost %v allocations with 1 stopped follower, %v with %d", privateWakeEventFields, one, all, privateWakeFollowers)
	if one < privateWakeEventFields || all < privateWakeEventFields {
		t.Fatalf("%d fields of an event cost %v allocations with 1 stopped follower and %v with %d; want one a field or more, since the wakes read the event", privateWakeEventFields, one, all, privateWakeFollowers)
	}
	if all > 2*one {
		t.Errorf("%d fields of an event cost %v allocations with %d stopped followers and %v with 1; want no more for each follower, since the event is decoded once", privateWakeEventFields, all, privateWakeFollowers, one)
	}
}

func TestAFailedDeliveryOfAPrivateEventIsNotReportedInPublic(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, topic string
		wakes                []string
	}{
		{"the subject alone is private", privateLaneEvent, privEvent, []string{"private.PRIV." + bus.LegionWakeTopic}},
		{"the envelope's topic alone is private, on a subject that anyone publishes", followedTeamTopic, privateLaneEvent, nil},
		{"the envelope's topic alone is private, on another issue's subject", infraEvent, privateLaneEvent, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateWakeRig(t, "PRIV")
			harness := rig.harness
			const follower = "ses_follows_everything"
			rig.agentOf(t, follower, "priv")
			registerScoped(t, rig.known, "of-priv", []string{"PRIV"}, follower)
			putWakeFollower(t, harness, follower, ">", true)
			putWakeFollower(t, harness, "ses_refuses_the_mode", issueWild, false)
			handler := durableTestHandler(t, wireTestRoleForwarder(t, rig.cfg()))
			item := listenerTestEnvelope(row.topic, "private-refused")
			item.Payload = `{"delivery":{"mode":"bogus"}}`
			stored := storeOnSubject(t, harness, row.subject, item)
			requireNothingInPublic(t, harness, func() { handFollowedMessage(t, harness.client, handler, stored) })
			requireWakesOn(t, "a message on "+row.subject+" with the topic "+row.topic, everyWakeOf(t, harness.client, wakeKindFollowed, follower), row.wakes...)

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
