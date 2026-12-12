package intake

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Dispatch's outbox publishes the events of different issues out of id order: event 5 (CAPTURE-4)
// reaches the stream before event 4 (CAPTURE-3). Retention takes event 5 alone, so the first
// event the stream still holds after the gap has a lower id than the event it lost. The repair
// reads past that first retained id, and every event applies once.
func TestARepairReadsALostEventWhoseIDIsAboveTheFirstRetainedOne(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		four := r.h.make(4, "CAPTURE-3")
		five := r.h.publish(r.js, 5, "CAPTURE-4")
		publish(t, r.js, issueSubject("CAPTURE-3"), four)
		r.publishEvents(t, "CAPTURE-3", 6, 9)
		return five.Sequence + 1
	})
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
	waitDelivered(t, r.stream, r.name)
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: event 5, lost with an id above the first retained event's, must be re-read", got)
	}
}

// The other end of the same reordering: event 3 (CAPTURE-4) reaches the stream after event 4
// (CAPTURE-3), so the checkpoint's Dispatch id is 4 while event 3 is still to come. Retention takes
// event 3. The repair reads below the checkpoint's id, and every event applies once.
func TestARepairReadsALostEventWhoseIDIsBelowTheCheckpoints(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	var threeEnvelope []byte
	r.checkpoint(t, r.name, seqWrites(), func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 1, 2)
		threeEnvelope = r.h.make(3, "CAPTURE-4")
		return r.h.publish(r.js, 4, "CAPTURE-3").Sequence
	})
	testwait.Eventually(t, "the checkpoint's Dispatch id is event 4's", func() bool {
		var id *int64
		err := r.pool.QueryRow(t.Context(), `select checkpoint_dispatch_id from intake_epochs where consumer = $1 order by epoch desc limit 1`, r.name).Scan(&id)
		return err == nil && id != nil && *id == 4
	})
	r.lose(t, r.name, func() uint64 {
		three := publish(t, r.js, issueSubject("CAPTURE-4"), threeEnvelope)
		r.publishEvents(t, "CAPTURE-3", 5, 9)
		return three.Sequence + 1
	})
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
	waitDelivered(t, r.stream, r.name)
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: event 3, lost with an id below the checkpoint's, must be re-read", got)
	}
}

// A consumer created for the first time starts at the next message, and loses its durable before
// it acknowledges anything. Events 1 and 2, published before the consumer existed and created
// two hours before it, are history: the repair of the range it lost applies none of them.
func TestANewConsumerLostBeforeItsFirstAckReplaysNoHistory(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	old := time.Now().Add(-2 * time.Hour)
	for id := int64(1); id <= 2; id++ {
		publish(t, r.js, issueSubject("CAPTURE-3"), r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", old)))
	}
	startConsume(t, r.js, r.spec, r.pool, seqWrites())()
	r.lose(t, r.name, func() uint64 { return r.publishEvents(t, "CAPTURE-3", 3, 9).Sequence })
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
	waitDelivered(t, r.stream, r.name)
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(3, 9)) {
		t.Fatalf("applied %v, want events 3 to 9 once: events 1 and 2 were published before the consumer existed, two hours before it", got)
	}
}

// Dispatch's outbox can publish an event minutes after it created it, so a consumer created in
// between is given it on the stream. A consumer that loses its durable before it acknowledges the
// event leaves it to the repair, which applies it: its low bound is a reorder window below the
// chain start. Event 1, created two hours before the consumer, is history and never applies.
//
// Above the cursor: event 2 has an id above the consumer's first cursor (event 1's). Below the
// cursor: event 3, of another issue, reached the stream before the consumer existed, so the cursor
// is event 3's and event 2 lies below it; the repair reads below the cursor too, and so it applies
// event 3, created within the window, as well. The live path never gave the consumer event 3; the
// boot's listing covered its issue, and applying it again reads that issue back.
func TestARepairAppliesAnEventCreatedBeforeItsConsumerAndPublishedAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// beforeTheCursor is whether event 3 is published before the consumer exists.
		beforeTheCursor bool
		want            []string
	}{
		{"above-the-cursor", false, numbers(2, 6)},
		{"below-the-cursor", true, numbers(2, 6)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			now := time.Now()
			publish(t, r.js, issueSubject("CAPTURE-3"), r.h.put(1, "CAPTURE-3", r.h.issueEvent(1, "CAPTURE-3", now.Add(-2*time.Hour))))
			two := r.h.put(2, "CAPTURE-3", r.h.issueEvent(2, "CAPTURE-3", now.Add(-2*time.Minute)))
			if tc.beforeTheCursor {
				publish(t, r.js, issueSubject("CAPTURE-4"), r.h.put(3, "CAPTURE-4", r.h.issueEvent(3, "CAPTURE-4", now.Add(-time.Minute))))
			}
			r.open(t)
			var chainStart time.Time
			if err := r.pool.QueryRow(t.Context(), `select chain_started_at from intake_epochs where consumer = $1`, r.name).Scan(&chainStart); err != nil {
				t.Fatal(err)
			}
			if !chainStart.After(now.Add(-2 * time.Minute)) {
				t.Fatalf("the chain started at %s, want after event 2's creation at %s", chainStart, now.Add(-2*time.Minute))
			}
			r.lose(t, r.name, func() uint64 {
				publish(t, r.js, issueSubject("CAPTURE-3"), two)
				if !tc.beforeTheCursor {
					r.h.publish(r.js, 3, "CAPTURE-4")
				}
				r.publishEvents(t, "CAPTURE-3", 4, 4)
				return r.publishEvents(t, "CAPTURE-3", 5, 6).Sequence - 1
			})
			defer runConsumers(t, r.open(t), seqWrites())()
			testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
			waitDelivered(t, r.stream, r.name)
			if got := sortedWrites(t, r.pool); !slices.Equal(got, tc.want) {
				t.Fatalf("applied %v, want %v: event 2, created before the consumer and published after it, was lost to the gap and must be repaired; event 1 is history", got, tc.want)
			}
		})
	}
}

// A consumer created on a stream that holds no Dispatch message has no Dispatch cursor until it
// acknowledges one. When it loses its durable before that, no range of the global log is known to
// cover what it lost, so the repair reads none: intake stops with an error naming the boot's
// listing and catch-up, which the daemon's restart runs and which resolves the gap.
func TestADispatchGapWithNoCursorStopsIntakeForTheBootCatchUp(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	startConsume(t, r.js, r.spec, r.pool, seqWrites())()
	r.lose(t, r.name, func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 9).Sequence })
	consumers := r.open(t)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- consumers.Run(runCtx, seqWrites()) }()
	err := testwait.ReceiveWithin(t, 30*time.Second, "Run's error for a Dispatch gap with no cursor",
		"intake must stop for the boot's listing and catch-up instead of reading the global log from its start", done)
	if err == nil || !strings.Contains(err.Error(), "listing and catch-up") {
		t.Fatalf("Run = %v, want an error naming the boot's listing and catch-up", err)
	}
	if reads := r.h.reads(); len(reads) != 0 {
		t.Fatalf("the repair read the global log after %v, want no read", reads)
	}
	if got := sortedWrites(t, r.pool); len(got) != 0 {
		t.Fatalf("applied %v, want nothing before the boot's catch-up", got)
	}
}

// The first message the stream holds after a gap does not decode. The live path gives such a
// message up and goes on; the repair does not need it either: the gap resolves, the lost events
// apply, and so does the event after the undecodable one.
func TestAnUndecodableMessageAtTheGapsEdgeDoesNotHoldDispatchIntake(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		poison := publish(t, r.js, issueSubject("CAPTURE-3"), []byte(`{`))
		r.h.publish(r.js, 9, "CAPTURE-3")
		return poison.Sequence
	})
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, 5*time.Second), 50*time.Millisecond,
		"the gap resolved and event 9 applied", func() bool {
			return openGaps(t, r.pool, r.name) == 0 && slices.Contains(sortedWrites(t, r.pool), "9")
		})
	waitDelivered(t, r.stream, r.name)
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once", got)
	}
}

// A Dispatch repair whose log read keeps failing keeps its gap, past the bound a failed message is
// given up at: the events the gap lost cannot apply before the ones after them until Dispatch
// answers, so the fetch waits at the gate, and each try waits the delay a failed message waits,
// doubling to NakDelayCap. Once Dispatch answers, the lost events apply, then the rest, and the gap
// resolves with nothing given up.
func TestADispatchRepairKeepsItsGapThroughADispatchOutage(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 2, time.Nanosecond
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
	var down atomic.Bool
	down.Store(true)
	gate := r.h.gate(func(int) error {
		if down.Load() {
			return errors.New("Dispatch's log answered 503")
		}
		return nil
	}, 0)
	r.spec.ReadDispatchLog = gate.read
	defer runConsumers(t, r.open(t), seqWrites())()
	// Three times the give-up bound's count.
	const outage = 6
	testwait.Eventually(t, "the repair failed past its give-up bound, or its gap closed", func() bool {
		return len(gate.times()) >= outage || openGaps(t, r.pool, r.name) == 0
	})
	if open := openGaps(t, r.pool, r.name); open != 1 {
		note, givenUp := latestGap(t, r.pool, r.name)
		t.Fatalf("the gap closed during the outage (given up %t, note %q): its lost events are lost with no record", givenUp, note)
	}
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 3)) {
		t.Fatalf("applied %v during the outage, want events 1 to 3: event 9 waits for the events the gap lost", got)
	}
	times := gate.times()
	for i := 1; i < outage; i++ {
		if want, waited := nakDelay(uint64(i), r.spec), times[i].Sub(times[i-1]); waited < want {
			t.Fatalf("try %d came %v after the one before, want at least %v, the delay of failure %d capped at %v", i+1, waited, want, i, r.spec.NakDelayCap)
		}
	}
	down.Store(false)
	testwait.Eventually(t, "the gap resolved once Dispatch answered", func() bool { return openGaps(t, r.pool, r.name) == 0 })
	waitDelivered(t, r.stream, r.name)
	if got := writeHandlers(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want events 1 to 9 once, in order", got)
	}
	if note, givenUp := latestGap(t, r.pool, r.name); givenUp || !strings.Contains(note, "0 given up") {
		t.Fatalf("the gap closed with note %q, given up %t; want nothing given up", note, givenUp)
	}
}
