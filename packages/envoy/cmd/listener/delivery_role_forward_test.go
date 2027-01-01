package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	natsgo "github.com/nats-io/nats.go"
)

func TestARoleForwardIsStoredOncePerMessageAndTwoUnderOneChosenKeyTwice(t *testing.T) {
	t.Parallel()
	chosen := func(name string) contracts.Envelope {
		item := listenerTestEnvelope("", "shared-key")
		item.SourceEventID = "src-" + name
		return item
	}
	dispatch := listenerTestEnvelope("", "dispatch-7")
	dispatch.Source, dispatch.SourceEventID = "dispatch", "7"
	webhook := listenerTestEnvelope("", "github.guid-1")
	webhook.Source, webhook.SourceEventID = "github", "guid-1"
	for _, tc := range []struct {
		name, holder string
		sends        []contracts.Envelope
		want         uint64
	}{
		{"two envelopes under one key their caller chose", "ses_forward_chosen", []contracts.Envelope{chosen("first"), chosen("second")}, 2},
		{"a dispatch envelope sent twice", "ses_forward_dispatch", []contracts.Envelope{dispatch, dispatch}, 1},
		{"a webhook envelope sent twice", "ses_forward_webhook", []contracts.Envelope{webhook, webhook}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			const role = "forward-dedupe"
			if err := harness.sessions.Put(tc.holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatalf("register the holder: %v", err)
			}
			if _, _, err := harness.registry.SetRole(tc.holder, "test-machine", role, false); err != nil {
				t.Fatalf("claim the role: %v", err)
			}
			subject := contracts.LegacyAgentSubject(tc.holder)
			forwardThrough := startRoleForward(harness.client, clock.Real(), servesEachRole)

			for index, item := range tc.sends {
				cfg := harness.config
				cfg.dedupeCache, cfg.attemptCache = dedupe.New[bus.MsgKey](10*time.Minute), dedupe.New[bus.MsgKey](5*time.Minute)
				t.Cleanup(cfg.dedupeCache.Stop)
				t.Cleanup(cfg.attemptCache.Stop)
				var forwardErr error
				forwards := 0
				cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
					forwards++
					wait, err := forwardThrough(ctx, subject, item, msgID, timeout, keep)
					if err != nil {
						forwardErr = err
						return nil, err
					}
					return func() (bus.StoredAck, error) {
						var ack bus.StoredAck
						ack, forwardErr = wait()
						return ack, forwardErr
					}, nil
				}
				cfg = wireTestRoleForwarder(t, cfg)
				item.Topic = contracts.RoleTopicPrefix + role
				item.Payload = `{"type":"worker-queued"}`
				item.IssuedAt = contracts.NowMillis()
				coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				cfg.roleForwards.settled(t)
				if forwards != 1 || forwardErr != nil {
					t.Fatalf("delivery %d forwarded %d times, the last returning %v; want one forward that returned nil", index+1, forwards, forwardErr)
				}
			}
			if _, err := harness.client.JS().Publish(subject+"_after", []byte("{}")); err != nil {
				t.Fatalf("publish the message after the forwards: %v", err)
			}
			info, err := harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if got := info.State.Subjects[subject]; got != tc.want {
				t.Fatalf("the stream holds %d copies on %s after %d forwards, want %d", got, subject, len(tc.sends), tc.want)
			}
		})
	}
}
