package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

type outageEvaluator struct {
	t        *testing.T
	store    *memoryCheckpoint
	worker   evaluator
	reported reading
	resumed  time.Time
}

func newOutageEvaluator(t *testing.T, initial int) *outageEvaluator {
	t.Helper()
	store := &memoryCheckpoint{generation: 1}
	o := &outageEvaluator{t: t, store: store}
	o.worker = evaluator{
		state: newCheckpoint(epoch), store: store, generation: store.generation,
		ack: func(context.Context, []string) error { return nil },
		emit: func(r reading) error {
			if r.Lane == "other" {
				o.reported = r
			}
			return nil
		},
	}
	start := epoch.Add(10 * time.Second)
	o.commit(start.Add(time.Second), nil, starts(initial, start)...)
	stop := epoch.Add(7 * time.Minute)
	first := epoch.Add(time.Minute)
	o.commit(stop, new(fixture(int64(initial), first, new(int64(initial)), new(int64(0)))))
	state := "closed"
	if initial > 20 {
		state = "open"
	}
	o.want(int64(initial), state, "current", "")
	return o
}

func startOutageEvaluator(t *testing.T, initial, storedDuringStop int) *outageEvaluator {
	t.Helper()
	o := newOutageEvaluator(t, initial)
	stop := time.Unix(0, o.worker.state.Last).UTC()
	state := o.reported.State

	o.restart()
	o.resumed = stop.Add(2 * time.Hour)
	retained := make([]countEvent, 0, storedDuringStop)
	for i := range storedDuringStop {
		retained = append(retained, event(fmt.Sprintf("outage-store-%d", i), stop.Add(10*time.Minute), storeStarted))
	}
	o.commit(o.resumed, nil, retained...)
	o.want(int64(initial+storedDuringStop), state, "unreconciled", "untrusted")
	return o
}

func (o *outageEvaluator) restart() {
	o.t.Helper()
	saved, err := decodeCheckpoint(o.store.body, epoch)
	if err != nil {
		o.t.Fatal(err)
	}
	for l := range laneCount {
		saved.Lanes[l].NativeOK = false
	}
	o.worker = evaluator{state: saved, store: o.store, generation: o.store.generation, ack: o.worker.ack, emit: o.worker.emit}
}

func (o *outageEvaluator) commit(now time.Time, samples *nativeSample, events ...countEvent) {
	o.t.Helper()
	batch := &countBatch{observed: now}
	for _, e := range events {
		batch.members = append(batch.members, countMember{event: &e, published: time.Unix(0, e.At).Add(time.Second)})
	}
	var native *nativeRead
	if samples != nil {
		native = &nativeRead{}
		native.samples[other] = *samples
	}
	if err := o.worker.commit(o.t.Context(), now, []delivery{{ackID: "batch", batch: batch}}, native); err != nil {
		o.t.Fatal(err)
	}
}

func (o *outageEvaluator) want(count int64, state, measurement, transport string) {
	o.t.Helper()
	if got := o.reported; got.Count != count || got.State != state || got.Measurement != measurement || got.Transport != transport {
		o.t.Fatalf("other reading = %+v, want count=%d state=%s measurement=%s transport=%q", got, count, state, measurement, transport)
	}
}

func TestNativeRecoveryAfterTwoHourEvaluatorStop(t *testing.T) {
	o := startOutageEvaluator(t, 21, 6)
	before := o.resumed.Add(time.Minute)
	after := before.Add(time.Minute)
	newStore := before.Add(15 * time.Second)
	o.commit(newStore.Add(2*time.Second), nil, event("first-post-restart-store", newStore, storeStarted))

	samples := fixture(28, after, new(int64(1)), nil)
	samples.acknowledged = make(map[time.Time]int64)
	samples.gauge[before] = 27
	o.commit(after.Add(3*time.Minute), &samples)
	o.want(28, "open", "current", "")

	o.restart()
	drain := after.Add(3*time.Minute + 15*time.Second)
	confirmed := make([]countEvent, 0, 8)
	for i := range 8 {
		confirmed = append(confirmed, event(fmt.Sprintf("drained-%d", i), drain, acknowledged))
	}
	o.commit(drain.Add(2*time.Second), nil, confirmed...)
	o.want(20, "open", "unreconciled", "")

	cut := drain.Truncate(time.Minute).Add(time.Minute)
	samples = fixture(20, cut, new(int64(0)), new(int64(8)))
	for at := after.Add(time.Minute); at.Before(cut); at = at.Add(time.Minute) {
		samples.published[at], samples.acknowledged[at] = 0, 0
	}
	o.commit(cut.Add(3*time.Minute), &samples)
	o.want(20, "closed", "current", "")
	o.restart()
	o.commit(cut.Add(3*time.Minute+checkpointInterval), nil)
	o.want(20, "closed", "unreconciled", "")
}

func TestNativeRecoveryDoesNotCloseFromRepeatedFalseLowGauges(t *testing.T) {
	o := startOutageEvaluator(t, 21, 1)
	cut := o.resumed.Add(2 * time.Minute)
	samples := fixture(0, cut, new(int64(0)), new(int64(0)))
	samples.gauge[cut.Add(-time.Minute)] = 0

	// None of the 22 stored copies has been acknowledged. A recent quiet
	// interval can corroborate its net change of zero, but not its depth.
	o.commit(cut.Add(3*time.Minute), &samples)
	if got := o.reported; got.State != "open" || got.Measurement == "current" || got.Count < 21 {
		t.Fatalf("false low gauges certified a changed backlog: %+v", got)
	}
}

func TestEvaluatorReplaysRetainedCountsAfterAnOutage(t *testing.T) {
	o := newOutageEvaluator(t, 21)
	stopped := epoch.Add(7 * time.Minute)
	stored := event("retained-publish", stopped.Add(time.Minute), storeStarted)
	confirmed := event("retained-ack", stopped.Add(2*time.Minute), acknowledged)
	resumed := stopped.Add(2 * time.Hour)

	o.restart()
	o.commit(resumed, nil, confirmed)
	o.want(20, "open", "unreconciled", "untrusted")

	// The relay can deliver an older member in a later batch and redeliver
	// another member after its previous evaluator had saved the checkpoint.
	o.restart()
	o.commit(resumed.Add(10*time.Second), nil, stored, confirmed)
	o.want(21, "open", "unreconciled", "untrusted")

	saved, err := decodeCheckpoint(o.store.body, resumed)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []logID{stored.ID, confirmed.ID} {
		if !slices.ContainsFunc(saved.Lanes[other].Journal, func(entry journalEntry) bool { return entry.ID == id }) {
			t.Fatalf("retained original %v is missing from the durable journal", id)
		}
	}
}

func TestNativeRecoveryAfterThirtyMinuteMonitoringGap(t *testing.T) {
	o := newOutageEvaluator(t, 20)
	abandoned := epoch.Add(7*time.Minute + 15*time.Second)
	o.commit(abandoned.Add(2*time.Second), nil, event("abandoned", abandoned, storeStarted))
	for now := abandoned.Add(5 * time.Minute); now.Before(epoch.Add(40 * time.Minute)); now = now.Add(5 * time.Minute) {
		o.commit(now, nil)
	}
	o.want(21, "open", "unreconciled", "")

	now := epoch.Add(40 * time.Minute)
	after := now.Add(-3 * time.Minute)
	samples := fixture(20, after, new(int64(0)), new(int64(0)))
	samples.gauge[after.Add(-time.Minute)] = 20
	o.commit(now, &samples)
	o.want(20, "closed", "current", "")
}

func TestNativeRecoveryKeepsAnUninterruptedBreach(t *testing.T) {
	o := newOutageEvaluator(t, 21)
	abandoned := epoch.Add(7*time.Minute + 15*time.Second)
	o.commit(abandoned.Add(2*time.Second), nil, event("one-unstored-try", abandoned, storeStarted))
	for now := abandoned.Add(5 * time.Minute); now.Before(epoch.Add(40 * time.Minute)); now = now.Add(5 * time.Minute) {
		o.commit(now, nil)
	}
	o.want(22, "open", "unreconciled", "")

	now := epoch.Add(40 * time.Minute)
	cut := now.Add(-3 * time.Minute)
	samples := fixture(21, cut, new(int64(0)), new(int64(0)))
	samples.gauge[cut.Add(-time.Minute)] = 21
	o.commit(now, &samples)
	o.want(21, "open", "current", "")

	checkpoint, err := decodeCheckpoint(o.store.body, now)
	if err != nil {
		t.Fatal(err)
	}
	got := checkpoint.Lanes[other].estimate(now.UnixNano(), 20)
	if want := epoch.Add(10 * time.Second); got.since != want.UnixNano() {
		t.Fatalf("above-threshold time changed across native recovery: got %s, want %s",
			time.Unix(0, got.since).UTC(), want)
	}
}

func TestNativeRecoveryRetainsConservationDuringShortMonitoringGap(t *testing.T) {
	o := newOutageEvaluator(t, 21)
	abandoned := epoch.Add(7*time.Minute + 15*time.Second)
	o.commit(abandoned.Add(2*time.Second), nil, event("short-gap-abandoned-store", abandoned, storeStarted))
	o.commit(epoch.Add(15*time.Minute), nil)

	now := epoch.Add(23 * time.Minute)
	after := now.Add(-3 * time.Minute)
	samples := fixture(21, after, new(int64(0)), new(int64(0)))
	samples.gauge[after.Add(-time.Minute)] = 21
	o.commit(now, &samples)
	o.want(22, "open", "unreconciled", "")

	for at := epoch.Add(2 * time.Minute); at.Before(after); at = at.Add(time.Minute) {
		samples.published[at], samples.acknowledged[at] = 0, 0
	}
	o.commit(now.Add(checkpointInterval), &samples)
	o.want(21, "open", "current", "")
}

func TestNativeRecoveryRejectsInsufficientEvidence(t *testing.T) {
	for _, test := range []string{
		"single gauge",
		"contradictory gauges",
		"first gauge at the blind boundary",
		"unread acknowledgment series",
		"missing publication delta",
		"native activity disagrees despite matching net change",
		"unmatched correction",
		"start crossing the first gauge",
		"start crossing the final gauge",
		"confirmation just after the final gauge",
		"missing native tail",
		"contradictory native tail",
	} {
		t.Run(test, func(t *testing.T) {
			o := startOutageEvaluator(t, 21, 6)
			before := o.resumed.Add(time.Minute)
			if test == "first gauge at the blind boundary" {
				before = o.resumed
			}
			after := before.Add(time.Minute)
			at := before.Add(15 * time.Second)
			now := after.Add(3 * time.Minute)
			samples := fixture(28, after, new(int64(1)), new(int64(0)))
			samples.gauge[before] = 27
			wantCount := int64(28)
			switch test {
			case "single gauge":
				delete(samples.gauge, before)
				samples.gauge[after] = 1
			case "contradictory gauges":
				samples.gauge[after] = 29
			case "unread acknowledgment series":
				samples.acknowledged = nil
			case "missing publication delta":
				delete(samples.published, after)
			case "native activity disagrees despite matching net change":
				samples.published[after], samples.acknowledged[after] = 2, 1
			case "unmatched correction":
				correction := before.Add(12 * time.Second)
				o.commit(correction.Add(2*time.Second), nil, event("unmatched-correction", correction, notStored))
				wantCount--
			case "start crossing the first gauge":
				crossing := before.Add(-time.Second)
				o.commit(crossing.Add(2*time.Second), nil, event("first-boundary-start", crossing, storeStarted))
				wantCount++
			case "start crossing the final gauge":
				at = after.Add(-time.Second)
			case "missing native tail", "contradictory native tail":
				now = now.Add(time.Minute)
				tail := after.Add(time.Minute)
				samples.published[tail], samples.acknowledged[tail] = 0, 1
				if test == "contradictory native tail" {
					samples.gauge[tail] = 27
				}
			}
			o.commit(at.Add(2*time.Second), nil, event("new-store", at, storeStarted))
			if test == "confirmation just after the final gauge" {
				confirmation := after.Add(time.Second)
				o.commit(confirmation.Add(2*time.Second), nil, event("post-cut-confirmation", confirmation, acknowledged))
				wantCount--
			}
			o.commit(now, &samples)
			o.want(wantCount, "open", "unreconciled", "untrusted")
		})
	}
}

func TestNativeRecoveryDoesNotBackdateANewPage(t *testing.T) {
	o := startOutageEvaluator(t, 20, 6)
	before := o.resumed.Add(time.Minute)
	after := before.Add(time.Minute)
	now := after.Add(3 * time.Minute)
	samples := fixture(26, after, new(int64(0)), new(int64(0)))
	samples.gauge[before] = 26
	o.commit(now, &samples)
	o.want(26, "closed", "current", "")

	drain := now.Add(5 * time.Second)
	confirmed := make([]countEvent, 0, 6)
	for i := range 6 {
		confirmed = append(confirmed, event(fmt.Sprintf("first-drain-%d", i), drain, acknowledged))
	}
	o.commit(drain.Add(2*time.Second), nil, confirmed...)
	o.want(20, "closed", "current", "")

	cut := now.Add(time.Minute)
	for at := after.Add(time.Minute); !at.After(cut); at = at.Add(time.Minute) {
		samples.published[at], samples.acknowledged[at] = 0, 0
	}
	samples.gauge[cut], samples.acknowledged[cut] = 20, 6
	o.commit(cut.Add(3*time.Minute), &samples)
	o.want(20, "closed", "current", "")

	breach := cut.Add(3*time.Minute + 15*time.Second)
	o.commit(breach.Add(2*time.Second), nil, event("new-breach", breach, storeStarted))
	for at := cut.Add(time.Minute); !at.After(cut.Add(6 * time.Minute)); at = at.Add(time.Minute) {
		samples.published[at], samples.acknowledged[at] = 0, 0
		samples.gauge[at] = 20
		if at.After(breach) {
			samples.gauge[at] = 21
		}
	}
	samples.published[breach.Truncate(time.Minute).Add(time.Minute)] = 1
	deadline := breach.Add(5*time.Minute + 45*time.Second)
	o.commit(deadline.Add(-time.Second), &samples)
	o.want(21, "closed", "current", "")
	o.commit(deadline, &samples)
	o.want(21, "open", "current", "")
}
