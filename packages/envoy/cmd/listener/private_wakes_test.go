package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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

func TestAPrivateEventWakesNoFollowerAndIsCounted(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const stopped, gone, author = "ses_stopped_private_follower", "ses_gone_private_follower", "ses_private_author"
	putWakeFollower(t, harness, stopped, "notifications.dispatch.issue.PRIV.PRIV-1.>", true)
	putWakeFollower(t, harness, "ses_stopped_legacy_follower", "notifications.dispatch.issue.PRIV-1.>", true)
	putWakeFollower(t, harness, author, issueWild, true)
	putWakeFollower(t, harness, "ses_stopped_elsewhere", "notifications.dispatch.issue.PRIV.PRIV-2.>", true)
	putWakeFollower(t, harness, gone, issueWild, false)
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
	body := metricsBody(t, harness)
	for reason, want := range map[string]int64{privateWakeStopped: 2, privateWakeGone: 1} {
		if got := counterValue(t, body, privateWakesUnsentMetric+`{reason="`+reason+`"}`); got != want {
			t.Errorf("%s{reason=%q} = %d after two events of one interval, want %d", privateWakesUnsentMetric, reason, got, want)
		}
	}
	lines := slices.Collect(strings.Lines(harness.logs.Lines(privateWakesUnsentLine)))
	if len(lines) != 1 {
		t.Fatalf("the listener logged %d lines of the wakes it did not send, want 1: %v", len(lines), lines)
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil || line["project"] != "PRIV" || strings.Contains(lines[0], "PRIV-1") {
		t.Errorf("the line of the wakes it did not send is %s (%v), want project PRIV and no issue", lines[0], err)
	}

	reports := subscribeWakes(t, harness.client.Conn)
	handFollowedMessage(t, harness.client, handler, storeOnSubject(t, harness, privEvent, event(privEvent, "public-1")))
	heard := heardFollowedWakes(t, harness.client.Conn, reports)
	for _, follower := range []string{stopped, gone} {
		if !slices.ContainsFunc(heard, func(wake followedWakeOnWire) bool { return wake.Session == follower && wake.Topic == privEvent }) {
			t.Errorf("a public event woke %+v, want a wake of %s that names %s", heard, follower, privEvent)
		}
	}
}

func TestAPrivateEventCountsTheAbsentFollowersWhoseTopicNamesNoProject(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	putWakeFollower(t, harness, "ses_stopped_key_wildcard", issueKeyWild, true)
	putWakeFollower(t, harness, "ses_gone_key_wildcard", issueKeyWild, false)
	putWakeFollower(t, harness, "ses_stopped_other_type", issueKeyWildElse, true)
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	stored := storeOnSubject(t, harness, privateLaneEvent, listenerTestEnvelope(privateLaneEvent, "private-key-wildcard"))
	requireNothingInPublic(t, harness, func() { handFollowedMessage(t, harness.client, handler, stored) })
	body := metricsBody(t, harness)
	for _, reason := range []string{privateWakeStopped, privateWakeGone} {
		if got := counterValue(t, body, privateWakesUnsentMetric+`{reason="`+reason+`"}`); got != 1 {
			t.Errorf("%s{reason=%q} = %d after one event on %s, want 1 for the follower of %s", privateWakesUnsentMetric, reason, got, privateLaneEvent, issueKeyWild)
		}
	}
}

const (
	privateWakeAllocsChildEnv   = "ENVOY_TEST_PRIVATE_WAKE_ALLOCS_CHILD"
	privateWakeFollowers        = 64
	privateWakeAllocsAFollower  = 4
	privateWakeAllocsFewSubject = "private.PRIV.notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	privateWakeAllocsAllSubject = "private.PRIV.notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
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
	allocations := func(subject string) float64 {
		frame := checkedStoredFrame(t, subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, subject)))
		return testing.AllocsPerRun(10, func() { countPrivateWakes(cfg, frame) })
	}
	one, all := allocations(privateWakeAllocsFewSubject), allocations(privateWakeAllocsAllSubject)
	alonetest.Measured(t, "%v allocations for an event with 1 stopped follower, %v for one with %d", one, all, privateWakeFollowers)
	if most := one + privateWakeAllocsAFollower*privateWakeFollowers; all > most {
		t.Errorf("the count of an event with %d stopped followers makes %v allocations and that of one with 1 makes %v; want at most %v, since the event is decoded once", privateWakeFollowers, all, one, most)
	}
}

func TestAFailedDeliveryOfAPrivateEventIsNotReportedInPublic(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, topic string
		counted              int64
	}{
		{"the subject alone is private", privateLaneEvent, privEvent, 1},
		{"the envelope's topic alone is private, on a subject that anyone publishes", followedTeamTopic, privateLaneEvent, 0},
		{"the envelope's topic alone is private, on another issue's subject", infraEvent, privateLaneEvent, 0},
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
			if got := counterValue(t, metricsBody(t, harness), privateWakesUnsentMetric+`{reason="`+privateWakeStopped+`"}`); got != row.counted {
				t.Errorf("%s{reason=%q} = %d after a message on %s, want %d", privateWakesUnsentMetric, privateWakeStopped, got, row.subject, row.counted)
			}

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
