//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARegistrationReadsItsConsumerAgainAfterALeaderlessAnswer(t *testing.T) {
	t.Parallel()
	t.Run("the next read is answered", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		const sessionID = "ses_leaderless_once"
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatal("the test session names no consumer")
		}
		consumers := rig.deps.consumers.consumers
		var reads atomic.Int32
		consumers.SetInfoFault(func(name string) error {
			if name == consumer && reads.Add(1) == 1 {
				return leaderlessRead(name)
			}
			return nil
		})
		t.Cleanup(func() { consumers.SetInfoFault(nil) })

		answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
			t.Fatalf("the registration whose first read was answered 10008 = %s; want consumer delivery", answer.raw)
		}
		if got := reads.Load(); got < 2 {
			t.Fatalf("the registration read its consumer %d time(s); want a read after the 10008 answer", got)
		}
		if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("the consumer of %s after the registration: %v", sessionID, err)
		}
	})
	t.Run("control: every read answered so until the budget ends", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		holdRouteBounds(rig.deps)
		const sessionID = "ses_leaderless_always"
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatal("the test session names no consumer")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		consumers := rig.deps.consumers.consumers
		var reads atomic.Int32
		consumers.SetInfoFault(func(name string) error {
			if name != consumer {
				return nil
			}
			if reads.Add(1) >= 2 {
				cancel()
			}
			return leaderlessRead(name)
		})
		t.Cleanup(func() { consumers.SetInfoFault(nil) })

		var registration listenerwire.SubscribeRequest
		if err := json.Unmarshal([]byte(consumerRegistration(sessionID, "epoch-1")), &registration); err != nil {
			t.Fatalf("decode the registration: %v", err)
		}
		outcome, refused, unlock := rig.deps.consumers.consumerFor(ctx, nil, registration, []string{contracts.LegacyAgentSubject(sessionID)}, false, nil)
		unlock()
		if refused == nil || outcome.answer != nil {
			t.Fatalf("the registration whose every read was answered 10008 = %+v, refusal %+v; want a refusal", outcome, refused)
		}
		if refused.unanswered != nil || refused.filtered || refused.status != http.StatusServiceUnavailable || refused.Reason != refusal.ConsumerError {
			t.Fatalf("the refusal = %+v; want 503 %s for an answered call, with no filter settle", refused, refusal.ConsumerError)
		}
		if got := reads.Load(); got > 2 {
			t.Fatalf("the registration read its consumer %d times; want no read once its context ended", got)
		}
		if info, err := rig.consumers.Info(testwait.Context(t), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
		}
	})
}
