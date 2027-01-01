//go:build testhooks

package main

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

// A registration's create of a missing consumer that meets the consumer another call created
// first (jetstream.ErrConsumerExists, which runCreate settles by reading the consumer back) made
// no recreation of its own: a session whose relay found its consumer missing leaves that mark,
// and no lost restart counts, as none counts for a registration that found the consumer standing.
// That holds for a create that ends within the registration's grace (sendCreate) and for one that
// lands after the registration answered (land), and for a create whose answer did not come back
// where the read finds the consumer at another start than the create's.
func TestACreateThatFindsAConsumerAnotherCallMadeCountsNoLostRestart(t *testing.T) {
	t.Parallel()
	lostSeries := consumerRestartsMetric + `{reason="` + consumerRestartLost + `"}`
	madeByAnother := func(t *testing.T, rig *sessionConsumerRig, sessionID string) {
		t.Helper()
		if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
			t.Errorf("make %s's consumer as another call: %v", sessionID, err)
		}
	}
	countsOn := func(t *testing.T, rig *sessionConsumerRig, sessionID string) *metrics.Registry {
		t.Helper()
		met := metrics.New()
		counts := newSessionConsumerCounts(met)
		rig.deps.consumers.consumerCounts = counts
		counts.foundNone(context.Background(), sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 1})
		return met
	}
	t.Run("within the registration's grace", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		const sessionID = "ses_create_found_made"
		met := countsOn(t, rig, sessionID)
		name, _ := bus.SessionConsumerName(sessionID)
		consumers := rig.deps.consumers.consumers
		var made sync.Once
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != name {
				return nil
			}
			made.Do(func() { madeByAnother(t, rig, sessionID) })
			return jetstream.ErrConsumerExists
		})
		t.Cleanup(func() { consumers.SetCreateFault(nil) })
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		rig.requireConsumer(t, sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
	t.Run("an unanswered create that finds the consumer at another start", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		const sessionID = "ses_create_found_made_elsewhere"
		met := countsOn(t, rig, sessionID)
		fixed := rig.store(t, contracts.LegacyAgentSubject(sessionID))
		elsewhere := rig.store(t, contracts.LegacyAgentSubject(sessionID))
		name, _ := bus.SessionConsumerName(sessionID)
		consumers := rig.deps.consumers.consumers
		var made sync.Once
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != name {
				return nil
			}
			made.Do(func() {
				if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, elsewhere); err != nil {
					t.Errorf("make %s's consumer at %d as another call: %v", sessionID, elsewhere, err)
				}
			})
			return context.DeadlineExceeded
		})
		t.Cleanup(func() { consumers.SetCreateFault(nil) })
		answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if answer.Delivery == nil || answer.Delivery.ConsumerStart != elsewhere || elsewhere == fixed {
			t.Fatalf("the registration answered %s; want consumer_start %d, the start of the consumer another call made, not the fixed %d", answer.raw, elsewhere, fixed)
		}
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
	t.Run("after the registration answered", func(t *testing.T) {
		t.Parallel()
		rig, clock, _, start := heldCreateRig(t)
		const sessionID = "ses_create_found_made_late"
		met := countsOn(t, rig, sessionID)
		landed := make(chan struct{}, 1)
		rig.deps.consumers.afterLand = func(landedID string) {
			if landedID == sessionID {
				landed <- struct{}{}
			}
		}
		held := holdCreates(t, rig, sessionID, jetstream.ErrConsumerExists)
		answers := make(chan *httptest.ResponseRecorder, 1)
		registerInBackground(rig, sessionID, answers)
		testwait.Receive(t, "the registration's create to reach the hub", held.entered)
		clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
		clock.Advance(consumerCreateGrace)
		decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
		madeByAnother(t, rig, sessionID)
		held.let()
		testwait.Receive(t, "the create's landing", landed)
		rig.requireConsumer(t, sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
}
