//go:build testhooks

package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPausedProbeWhoseConsumerReadFailsKeepsTheConsumerAndBacksOff(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probe_read_fails"
	rig, fake, silent, e1, _ := relayInAProbe(t, sessionID)
	before := rig.sessionConsumer(t, sessionID)
	backoff := expireReceiptWaitIntoPause(t, fake, 2*relayPauseFirst)

	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	read := make(chan struct{})
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
		failed := false
		if consumer == name {
			once.Do(func() {
				failed = true
				close(read)
			})
		}
		if failed {
			return context.DeadlineExceeded
		}
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	fake.Set(backoff)
	testwait.Receive(t, "the probe's read of its consumer", read)

	next := backoff.Add(4 * relayPauseFirst)
	receipt := backoff.Add(relayReceiptWait)
	fake.AwaitArmedWhere(t, "the next pause backoff, or the receipt wait of a restart's frames", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, next.Equal) || slices.ContainsFunc(armed, receipt.Equal)
	})
	requireRelayStillPaused(t, fake, next, silent)
	requireSameConsumer(t, "a probe whose consumer read failed", before, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig, sessionID)

	fake.Set(next)
	requireFrames(t, silent.receive(t, 1), e1)
	requireSameConsumer(t, "the probe after the failed read", before, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig, sessionID)
}
