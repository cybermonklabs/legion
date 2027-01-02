package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

const relayFrameRoundTrips = 200

const relayFrameP99Bound = relaySettleGrace / 2

// The stopping relay's grace must cover the time from the session receiving a
// frame to the consumer's ack floor passing it. The p99 must stay below half
// that grace; a single slow frame can be replayed under its original event ID.
func TestAFramesRoundTripIsFarInsideTheRelaysSettleGrace(t *testing.T) {
	// Not parallel: its p99 round trip must stay under 375 ms (relayFrameP99Bound).
	rig := newRelayRig(t)
	const sessionID = "ses_frame_latency"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-latency"))
	subject := contracts.LegacyAgentSubject(sessionID)
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no session consumer name for %s", sessionID)
	}

	ackedPast := func(seq uint64) time.Time {
		var info *natsgo.ConsumerInfo
		var err error
		if !testwait.Holds(10*time.Second, 200*time.Microsecond, func() bool {
			info, err = rig.harness.client.JS().ConsumerInfo(bus.Stream, consumer)
			return err == nil && info.AckFloor.Stream >= seq
		}) {
			t.Fatalf("the relay never acked the message at stream sequence %d: %+v, %v", seq, info, err)
		}
		return time.Now()
	}

	roundTrips := make([]time.Duration, 0, relayFrameRoundTrips)
	for range relayFrameRoundTrips {
		_, seq := rig.storeEvent(t, subject)
		var frame relayedFrame
		select {
		case frame = <-standIn.frames:
		case <-time.After(15 * time.Second):
			t.Fatalf("the relay never sent the message at stream sequence %d to the session", seq)
		}
		roundTrips = append(roundTrips, ackedPast(seq).Sub(frame.arrived))
	}

	run := readFrameRoundTrips(roundTrips)
	t.Logf("%d frame round trips (the session's reply and the relay's ack after it): p50 %s, p90 %s, p99 %s, slowest %s, against relaySettleGrace %s",
		len(roundTrips), run.p50.Round(time.Microsecond), run.p90.Round(time.Microsecond), run.p99.Round(time.Microsecond), run.slowest.Round(time.Microsecond), relaySettleGrace)
	if failure := frameRoundTripFailure(run); failure != "" {
		t.Fatal(failure)
	}
}

type frameRoundTripRun struct {
	p50, p90, p99, slowest time.Duration
}

func readFrameRoundTrips(samples []time.Duration) frameRoundTripRun {
	slices.Sort(samples)
	return frameRoundTripRun{
		p50:     samples[len(samples)/2],
		p90:     samples[(len(samples)*90)/100],
		p99:     samples[(len(samples)*99)/100],
		slowest: samples[len(samples)-1],
	}
}

func frameRoundTripFailure(run frameRoundTripRun) string {
	if run.p99 < relayFrameP99Bound {
		return ""
	}
	return fmt.Sprintf("the p99 frame round trip is %s, half of relaySettleGrace (%s) or more: the grace is sized on this round trip and must be re-read (slowest %s)",
		run.p99, relaySettleGrace, run.slowest)
}

func frameRoundTripSamples(count int, each time.Duration, slow ...time.Duration) []time.Duration {
	samples := make([]time.Duration, 0, count+len(slow))
	for range count {
		samples = append(samples, each)
	}
	return append(samples, slow...)
}

// The gate rejects a p99 at or above the bound, not a single late frame.
func TestTheFrameRoundTripGateCatchesASlowRelay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		samples []time.Duration
		fails   bool
	}{
		{
			name:    "a quiet run",
			samples: frameRoundTripSamples(relayFrameRoundTrips, 5*time.Millisecond),
			fails:   false,
		},
		{
			name:    "one sample past the whole grace",
			samples: frameRoundTripSamples(relayFrameRoundTrips-1, 5*time.Millisecond, relaySettleGrace+150*time.Millisecond),
			fails:   false,
		},
		{
			name:    "a p99 just under the bound",
			samples: frameRoundTripSamples(relayFrameRoundTrips-2, 5*time.Millisecond, relayFrameP99Bound-time.Millisecond, 600*time.Millisecond),
			fails:   false,
		},
		{
			name:    "a p99 at the bound",
			samples: frameRoundTripSamples(relayFrameRoundTrips-2, 5*time.Millisecond, relayFrameP99Bound, 600*time.Millisecond),
			fails:   true,
		},
		{
			name:    "a p99 over the bound",
			samples: frameRoundTripSamples(relayFrameRoundTrips-2, 5*time.Millisecond, relayFrameP99Bound+10*time.Millisecond, 600*time.Millisecond),
			fails:   true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := readFrameRoundTrips(slices.Clone(row.samples))
			failure := frameRoundTripFailure(run)
			if (failure != "") != row.fails {
				t.Fatalf("a run with p99 %s and slowest %s: the gate answered %q, want a failure: %v", run.p99, run.slowest, failure, row.fails)
			}
		})
	}
}
