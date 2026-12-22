package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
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
		return len(gate.tries()) >= outage || openGaps(t, r.pool, r.name) == 0
	})
	if open := openGaps(t, r.pool, r.name); open != 1 {
		note, givenUp := latestGap(t, r.pool, r.name)
		t.Fatalf("the gap closed during the outage (given up %t, note %q): its lost events are lost with no record", givenUp, note)
	}
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 3)) {
		t.Fatalf("applied %v during the outage, want events 1 to 3: event 9 waits for the events the gap lost", got)
	}
	times := gate.tries()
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

// An event created two hours before the checkpoint's message and published after it (held back
// past the reorder window) is lost to retention. The repair's window opens an hour before the
// checkpoint, so it does not apply the event. An event the consumer would apply (an issue event of
// the daemon's project) is not passed over in silence: the gap's note counts it, and the gap closes
// as given up, which the state shows for a day. An event of another project whose issue the
// daemon does not watch is no fact here, as its live delivery would be: it is not counted, and the
// gap is not given up for it.
func TestARepairCountsAnEventHeldBackPastItsWindowAndGivesItsGapUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		key       string
		heldBack  bool
		wantNoted string
	}{
		{"own-issue-event", "CAPTURE-4", true, "1 created before the window, not applied"},
		{"unwatched-project", "OTHER-7", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			r.spec.RankWatch = nil
			r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
			r.lose(t, r.name, func() uint64 {
				publish(t, r.js, issueSubject(tc.key), r.h.put(4, tc.key, r.h.issueEvent(4, tc.key, time.Now().Add(-2*time.Hour))))
				r.publishEvents(t, "CAPTURE-3", 5, 8)
				return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
			})
			consumers := r.open(t)
			defer runConsumers(t, consumers, seqWrites())()
			testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
			waitDelivered(t, r.stream, r.name)
			if got, want := sortedWrites(t, r.pool), slices.Delete(numbers(1, 9), 3, 4); !slices.Equal(got, want) {
				t.Fatalf("applied %v, want %v: event 4 is beyond the window", got, want)
			}
			note, givenUp := latestGap(t, r.pool, r.name)
			if givenUp != tc.heldBack || tc.heldBack != strings.Contains(note, "created before the window") ||
				tc.heldBack && !strings.Contains(note, tc.wantNoted) {
				t.Fatalf("the gap closed with note %q, given up %t; want given up %t, the note counting event 4 as created before the window: %t",
					note, givenUp, tc.heldBack, tc.heldBack)
			}
			lag := consumers.Lag(t.Context())[dispatchDurable]
			if tc.heldBack && (lag.GivenUpGap == nil || lag.GivenUpGap.Note != note) || !tc.heldBack && lag.GivenUpGap != nil {
				t.Fatalf("the state's given-up gap = %+v, want it shown: %t", lag.GivenUpGap, tc.heldBack)
			}
		})
	}
}

// A Dispatch fact applies its own event's payload, so an issue event older than the newest issue
// event of its issue the daemon applied would set back an issue no record fences (an unrecorded
// one); the repair skips it, and the gap's note counts it. The applied sequence measures issue
// events alone (the write blockers.Mirror makes for each, which mirroredSeqWrites makes here),
// and Dispatch orders its events per owner, so an ask's answer or a document's approval with a
// lower sequence than an applied issue event is still news: the repair applies it.
//
// older-issue-events: events 1 and 2 of CAPTURE-3, created two minutes before the consumer, were
// published before it, so the boot's listing covered them; the consumer applies event 3 of the
// same issue and loses events 4 to 8. The window opens an hour before the chain start, so the
// repair reads events 1 and 2, which no consumer applied, and skips both. ask-answered and
// artifact-approved: event 4 of CAPTURE-3 is one of those, at sequence 4; the issue's update at
// sequence 5 reaches the stream first and applies; the durable is lost before event 4 is
// published, and retention takes event 4. The repair applies it.
func TestARepairSkipsAnEventOlderThanAnAppliedEventOfItsIssue(t *testing.T) {
	t.Parallel()
	t.Run("older-issue-events", func(t *testing.T) {
		t.Parallel()
		r := newLossRig(t)
		before := time.Now().Add(-2 * time.Minute)
		for id := int64(1); id <= 2; id++ {
			publish(t, r.js, issueSubject("CAPTURE-3"), r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", before)))
		}
		r.checkpoint(t, r.name, mirroredSeqWrites(), func() uint64 { return r.h.publish(r.js, 3, "CAPTURE-3").Sequence })
		r.lose(t, r.name, func() uint64 {
			r.publishEvents(t, "CAPTURE-3", 4, 8)
			return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
		})
		defer runConsumers(t, r.open(t), mirroredSeqWrites())()
		testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
		waitDelivered(t, r.stream, r.name)
		if got := writeHandlers(t, r.pool); !slices.Equal(got, numbers(3, 9)) {
			t.Fatalf("applied %v, want events 3 to 9 in order: events 1 and 2 are older than event 3 of their issue, which applied", got)
		}
		if note, givenUp := latestGap(t, r.pool, r.name); givenUp || !strings.Contains(note, "2 older than an applied event of their issue") {
			t.Fatalf("the gap closed with note %q, given up %t; want it resolved, its note counting events 1 and 2 as older than an applied event", note, givenUp)
		}
	})
	for _, tc := range []struct {
		name, fixture, suffix, fact string
	}{
		{"ask-answered", "ask-answered.json", "ask.answered", "intake.DispatchAskClosed"},
		{"artifact-approved", "artifact-approved.json", "artifact.approved", "intake.DispatchArtifact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			var older []byte
			r.checkpoint(t, r.name, mirroredSeqWrites(), func() uint64 {
				r.publishEvents(t, "CAPTURE-3", 1, 3)
				older = r.h.put(4, "CAPTURE-3", r.h.fixtureEvent(tc.fixture, 4, "CAPTURE-3"))
				return r.h.publish(r.js, 5, "CAPTURE-3").Sequence
			})
			r.lose(t, r.name, func() uint64 {
				publish(t, r.js, "notifications.dispatch.issue.CAPTURE-3."+tc.suffix, older)
				r.publishEvents(t, "CAPTURE-3", 6, 8)
				return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
			})
			defer runConsumers(t, r.open(t), mirroredSeqWrites())()
			testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
			waitDelivered(t, r.stream, r.name)
			if got, want := writeHandlers(t, r.pool), []string{"1", "2", "3", "5", tc.fact, "6", "7", "8", "9"}; !slices.Equal(got, want) {
				t.Fatalf("applied %v, want %v: event 4 is no issue event, so the issue's applied sequence does not order it", got, want)
			}
			if note, givenUp := latestGap(t, r.pool, r.name); givenUp || strings.Contains(note, "older than an applied event") {
				t.Fatalf("the gap closed with note %q, given up %t; want it resolved with nothing skipped", note, givenUp)
			}
		})
	}
}

// Dispatch answers every read of its global log but each page that holds one of the unreadable
// events, while every other event reads. The repair reads the range in smaller pages until it
// finds the run of events whose reads fail, tries the run again as a failing event is tried, and
// gives it up at that bound with one record of the whole run: the gap closes as given up, the
// events after the run apply, and the fetch goes on. Only a log no read of which answers holds
// the gap without a bound (TestADispatchRepairKeepsItsGapThroughADispatchOutage). The record names
// the run, since its events were never read: once the log answers, its replay reads the run again
// and applies each event of it, in order.
func TestARepairGivesUpTheOneEventItsLogCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unreadable []int64
		subject    string
	}{
		{"one-event", []int64{5}, "dispatch-log:5"},
		{"two-in-a-row", []int64{5, 6}, "dispatch-log:5-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
			r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 4, 2*time.Second
			r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
			r.lose(t, r.name, func() uint64 {
				r.publishEvents(t, "CAPTURE-3", 4, 8)
				return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
			})
			first, last := tc.unreadable[0], tc.unreadable[len(tc.unreadable)-1]
			var broken atomic.Bool
			broken.Store(true)
			r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
				if broken.Load() && after < last && after+int64(limit) >= first {
					return nil, fmt.Errorf("Dispatch answered 500 for a page of its log holding events %d to %d", first, last)
				}
				return r.h.log(ctx, after, limit)
			}
			defer runConsumers(t, r.open(t), seqWrites())()
			testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
				return openGaps(t, r.pool, r.name) == 0
			})
			waitDelivered(t, r.stream, r.name)
			var read []string
			for n := int64(1); n <= 9; n++ {
				if !slices.Contains(tc.unreadable, n) {
					read = append(read, strconv.FormatInt(n, 10))
				}
			}
			if got := writeHandlers(t, r.pool); !slices.Equal(got, read) {
				t.Fatalf("applied %v, want %v in order: the unreadable run given up, the rest applied", got, read)
			}
			rows, err := r.pool.Query(t.Context(), `select id, subject, coalesce(give_up_reason, '') from intake_failures where consumer = $1 and origin = 'repair'`, r.name)
			if err != nil {
				t.Fatal(err)
			}
			type given struct {
				id              int64
				subject, reason string
			}
			records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (given, error) {
				var g given
				var subject []byte
				err := row.Scan(&g.id, &subject, &g.reason)
				g.subject = string(subject)
				return g, err
			})
			if err != nil || len(records) != 1 || records[0].subject != tc.subject || records[0].reason != "bound" {
				t.Fatalf("repair records = %+v, %v; want one, %s, given up at the bound: every unreadable event covered", records, err, tc.subject)
			}
			if note, givenUp := latestGap(t, r.pool, r.name); !givenUp || !strings.Contains(note, "1 given up") {
				t.Fatalf("the gap closed with note %q, given up %t; want it given up, its note counting the unreadable run", note, givenUp)
			}
			broken.Store(false)
			answer, err := giveUpsOf(t, r.pool, r.spec, seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: records[0].id}, "operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
				t.Fatalf("the replay of the run's record answered %+v (%v), want it read again and applied", answer, err)
			}
			want := slices.Clone(read)
			for _, id := range tc.unreadable {
				want = append(want, strconv.FormatInt(id, 10))
			}
			if got := writeHandlers(t, r.pool); !slices.Equal(got, want) {
				t.Fatalf("applied %v after the replay, want %v", got, want)
			}
		})
	}
}

// An unreadable run's tries are counted on its record, as a failing repaired event's are
// (TestRepairGiveUpKeepsAttemptsAcrossRestart), so a restart keeps them: a record a daemon before
// the restart left at three tries, the first two hours ago, is given up at the fourth, the first
// try after the restart, with the bound at four tries and an hour. One try reads the log several
// times as it narrows to the run, so the record's count is what is checked.
func TestAnUnreadableRunKeepsItsTriesAcrossARestart(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 4, time.Hour
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
	earlier := unreadableRunMessage(r.spec.Project, r.name, unreadableRun{after: 4, through: 5})
	if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().NoteFailure(t.Context(), tx, earlier, 3, "an earlier daemon's third try", time.Now().Add(-2*time.Hour))
		return err
	}); err != nil {
		t.Fatalf("record the earlier daemon's tries: %v", err)
	}
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if after < 5 && after+int64(limit) >= 5 {
			return nil, errors.New("Dispatch answered 500 for a page of its log holding event 5")
		}
		return r.h.log(ctx, after, limit)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 3*time.Second, 3*time.Second), 20*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	var deliveries int
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select deliveries, coalesce(give_up_reason, '') from intake_failures where consumer = $1 and origin = 'repair'`,
		r.name).Scan(&deliveries, &reason); err != nil || deliveries != 4 || reason != "bound" {
		t.Fatalf("the run's record holds %d tries, give-up %q, %v; want four, given up at the bound", deliveries, reason, err)
	}
}
