package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestOwnedKeepWithFailedReadBackWarnsOnce(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	const sender, role = "ses_keep_unread_sender", "keep-logical-unread"
	_, uri := testnats.StartConfig(t, listenerGrant("$JS.API.STREAM.MSG.GET."+bus.Stream), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	subject := bus.KeptRoleSubject(role)
	relay := testnats.StartReplyHoldRelay(t, uri, subject)
	client := setupPublishTestClientOn(t, relay.URL())
	rig, met := newLogicalRig(t, client, uri, "ses_keep_unread_unused")
	delivery := *rig.deps.delivery
	delivery.clock = heldBoundsToTheGiveUp(t)
	rig.deps.delivery = &delivery
	key := uuid.NewString()
	before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
	pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
	awaitHeldAcknowledgement(t, relay, pending, "first keep acknowledgement before the denied read")
	loseHeldAcknowledgement(t, relay, client)
	awaitHeldAcknowledgement(t, relay, pending, "native Duplicate before the denied kept-copy read")
	if err := relay.Release(); err != nil {
		t.Fatal(err)
	}
	// The no-holder path keeps its native 404 when its keep fails.
	pending.answer(t).requireStatus(t, "request-owned keep with failed ownership read", http.StatusNotFound)
	requireLogicalChange(t, "request-owned keep with failed ownership read", met, bus.ProducerListenerPublish, before, logicalCounts{jetstream: 1, retries: 1})
	requireUnresolvedPublish(t, &logs, 0, bus.ProducerListenerPublish, subject, bus.KeptMsgID(bus.PublishDedupePrefix+key, role), "readback_failed", 1)
}

func TestAListenerUnansweredAtFinishWarnsOnceWithoutInferringStorage(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	const sender, target = "ses_finish_sender", "ses_finish_target"
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			from := len(logs.Records())
			uri := testnats.URL(t)
			relay := testnats.StartReplyHoldRelay(t, uri, route.subject)
			client := setupPublishTestClientOn(t, relay.URL())
			rig, met := newLogicalRig(t, client, uri, target)
			key := uuid.NewString()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			before := readLogicalCounts(t, met, route.producer)
			pending := rig.start(route.request(t, rig, map[string]any{"idempotency_key": key}).WithContext(ctx))
			awaitHeldAcknowledgement(t, relay, pending, "stored publication whose handling ends before its reply")
			relay.Drop()
			cancel()
			pending.answer(t)
			requireLogicalChange(t, "unanswered publication at Finish", met, route.producer, before, logicalCounts{jetstream: 1})
			dedupe := bus.PublishDedupePrefix + key
			if route.producer == bus.ProducerListenerSend {
				dedupe = contracts.AgentSendDedupeKey(target, key)
			}
			requireUnresolvedPublish(t, &logs, from, route.producer, route.subject, bus.ForwardMsgID(dedupe, route.subject), "no_readback", 1)
		})
	}
}

func TestAListenerProducerEnteredLocalNoSendCountsItsLogicalPublish(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_local_sender", "ses_local_target"
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			var cancel context.CancelFunc
			client := setupPublishTestClient(t, bus.WithAfterPublishTransport(func(subject string, _ bool) {
				if subject == route.subject && cancel != nil {
					cancel()
				}
			}))
			rig, met := newLogicalRig(t, client, testnats.URL(t), target)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cancel = stop
			before := readLogicalCounts(t, met, route.producer)
			answer := serveLimited(t, rig.mux, rig.harness.logs.String, route.request(t, rig, map[string]any{"idempotency_key": uuid.NewString()}).WithContext(ctx))
			if answer.status < 400 {
				t.Fatalf("local no-send answered %d, want refusal", answer.status)
			}
			if got := rig.storedOn(t, route.subject); got != 0 {
				t.Fatalf("local no-send stored %d records, want 0", got)
			}
			requireLogicalChange(t, "producer-entered local no-send", met, route.producer, before, logicalCounts{jetstream: 1})
		})
	}
}

func TestACoreForwardFollowedByARequestOwnedKeepCountsOneMixedPublish(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	const sender, holder, role = "ses_mixed_sender", "ses_mixed_holder", "keep-logical-mixed"
	uri := testnats.URL(t)
	subject := contracts.LegacyAgentSubject(holder)
	relay := testnats.StartReplyHoldRelay(t, uri, subject)
	client := setupPublishTestClientOn(t, relay.URL())
	rig, met := newLogicalRig(t, client, uri, "ses_mixed_unused")
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
	forwardClock := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.forwardRole = startRoleForward(client, forwardClock)
	rig.deps.delivery = &delivery
	key := uuid.NewString()
	before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
	pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
	awaitHeldAcknowledgement(t, relay, pending, "the core forward whose holder releases its role")
	relay.Drop()
	if _, err := rig.deps.registry.Remove(testwait.Context(t), holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}); err != nil {
		t.Fatal(err)
	}
	forwardClock.Advance(24 * time.Hour)
	answer := held(t, pending.answer(t))
	answer.requireStatus(t, "core forward followed by a request-owned keep", http.StatusAccepted)
	if !answer.Kept {
		t.Fatalf("mixed publication did not keep its message: %s", answer.raw)
	}
	awaitKeptHandoversIdle(t, rig.deps.delivery, role)
	requireLogicalChange(t, "core forward followed by request-owned keep", met, bus.ProducerListenerPublish, before, logicalCounts{other: 1, records: 1})
	requireUnresolvedPublish(t, &logs, 0, bus.ProducerListenerPublish, subject, bus.ForwardMsgID(roleForwardDedupePrefix+bus.PublishDedupePrefix+key, subject), "no_readback", 1)
}
