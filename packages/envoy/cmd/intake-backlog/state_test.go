package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

var epoch = time.Date(2026, 1, 1, 4, 40, 0, 0, time.UTC)

func event(id string, at time.Time, op operation) countEvent {
	return countEvent{other, journalEntry{At: at.UnixNano(), ID: identity(id), Op: op}}
}

func starts(n int, at time.Time) []countEvent {
	var out []countEvent
	for i := range n {
		out = append(out, event(fmt.Sprintf("start-%d", i), at, storeStarted))
	}
	return out
}

func applyAt(t *testing.T, state *checkpoint, now time.Time, events ...countEvent) {
	t.Helper()
	if err := state.apply(now, events); err != nil {
		t.Fatal(err)
	}
}

func fixture(count int64, at time.Time, published, acknowledged *int64) nativeSample {
	return nativeSample{
		gauge:        map[time.Time]int64{at: count},
		published:    nativePoint(at, published),
		acknowledged: nativePoint(at, acknowledged),
	}
}

func nativePoint(at time.Time, count *int64) map[time.Time]int64 {
	if count == nil {
		return nil
	}
	return map[time.Time]int64{at: *count}
}

func wantState(t *testing.T, c *checkpoint, now time.Time, wantCount int64, wantState, wantMeasurement string) {
	t.Helper()
	got := c.evaluate(other, now, false)
	if got.Count != wantCount || got.State != wantState || got.Measurement != wantMeasurement {
		t.Fatalf("other reading = %+v, want count=%d state=%s measurement=%s", got, wantCount, wantState, wantMeasurement)
	}
}

func TestStartBeforePublishOpensWithoutMoreTraffic(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	wantState(t, &state, start, 21, "closed", "unreconciled")
	wantState(t, &state, start.Add(5*time.Minute+44*time.Second), 21, "closed", "unreconciled")
	wantState(t, &state, start.Add(5*time.Minute+45*time.Second), 21, "open", "unreconciled")
	if got := state.evaluate(ci, start.Add(6*time.Minute), false); got.State != "closed" || got.Count != 0 {
		t.Fatalf("CI reading = %+v after only other-lane counts", got)
	}
}

func TestEachPhysicalPublishAttemptCountsEvenAfterAmbiguousSuccess(t *testing.T) {
	at := epoch.Add(10 * time.Second)
	confirmed := at.Add(time.Second)
	now := at.Add(6 * time.Minute)
	acks := []countEvent{
		event("first-copy-ack", confirmed, acknowledged),
		event("second-copy-ack", confirmed, acknowledged),
	}
	correct, control := newCheckpoint(epoch), newCheckpoint(epoch)
	applyAt(t, &correct, confirmed, starts(22, at)...)
	applyAt(t, &correct, confirmed, event("distinct-physical-retry", confirmed, storeStarted))
	applyAt(t, &correct, confirmed, acks...)
	wantState(t, &correct, now, 21, "open", "unreconciled")

	applyAt(t, &control, confirmed, starts(22, at)...)
	applyAt(t, &control, confirmed, acks...)
	wantState(t, &control, now, 20, "closed", "unreconciled")
}

func TestBackdatedFailureDoesNotInventADip(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	firstFailure := epoch.Add(10 * time.Second)
	secondFailure := epoch.Add(11 * time.Second)
	applyAt(t, &state, epoch.Add(time.Minute),
		event("failed-before-start", firstFailure, notStored),
		event("failed-after-start", secondFailure, storeStarted))
	applyAt(t, &state, epoch.Add(2*time.Minute),
		event("late-start", firstFailure, storeStarted),
		event("late-correction", secondFailure, notStored))
	wantState(t, &state, epoch.Add(6*time.Minute), 21, "open", "unreconciled")
}

func TestSignedCountSurvivesADecreaseBeforeAStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(time.Second)
	applyAt(t, &state, start, event("ack", start, acknowledged))
	wantState(t, &state, start, 0, "closed", "unreconciled")
	applyAt(t, &state, start, event("start", start, storeStarted))
	wantState(t, &state, start, 0, "closed", "unreconciled")
}

func TestStaleNativeZeroAndMissingActivityCannotClose(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(24, start)...)
	applyAt(t, &state, start.Add(time.Second), event("ack-1", start.Add(time.Second), acknowledged), event("ack-2", start.Add(time.Second), acknowledged))
	now := epoch.Add(9 * time.Minute)
	wantState(t, &state, now, 22, "open", "unreconciled")
	at := epoch.Add(time.Minute)
	state.reconcile(other, now, fixture(0, at, new(int64(24)), new(int64(2))))
	wantState(t, &state, now, 22, "open", "unreconciled")
	state.reconcile(other, now, fixture(0, at, nil, new(int64(2))))
	wantState(t, &state, now, 22, "open", "unreconciled")
	state.reconcile(other, now, fixture(22, at, new(int64(24)), new(int64(2))))
	wantState(t, &state, now, 22, "open", "current")
}

func TestBoundaryCrossingRetainsTheStartedPublish(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(55 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	first := epoch.Add(time.Minute)
	now := epoch.Add(7 * time.Minute)
	state.reconcile(other, now, fixture(0, first, new(int64(0)), new(int64(0))))
	wantState(t, &state, now, 21, "open", "unreconciled")
	second := first.Add(time.Minute)
	state.reconcile(other, now, nativeSample{
		gauge:        map[time.Time]int64{first: 0, second: 21},
		published:    map[time.Time]int64{first: 0, second: 21},
		acknowledged: map[time.Time]int64{first: 0, second: 0},
	})
	wantState(t, &state, now, 21, "open", "current")
}

func TestCorroboratedFrontierAbsorbsOneUnstoredStart(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(8 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	state.reconcile(other, now, fixture(20, epoch.Add(time.Minute), new(int64(20)), new(int64(0))))
	wantState(t, &state, now, 20, "closed", "current")
}

func TestSettledAcknowledgmentsReturnLaneToHealthy(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(10 * time.Second)
	applyAt(t, &state, start, starts(22, start)...)
	now := epoch.Add(7 * time.Minute)
	wantState(t, &state, now, 22, "open", "unreconciled")
	for i := range 2 {
		applyAt(t, &state, now, event(fmt.Sprintf("ack-%d", i), now, acknowledged))
	}
	wantState(t, &state, now.Add(time.Minute), 20, "open", "unreconciled")
	state.reconcile(other, now.Add(time.Minute), fixture(22, epoch.Add(time.Minute), new(int64(22)), new(int64(0))))
	if got := state.evaluate(other, now.Add(time.Minute), true); got.State != "open" || got.Measurement != "unreconciled" {
		t.Fatalf("incomplete count batch ended the incident: %+v", got)
	}
	wantState(t, &state, now.Add(time.Minute), 20, "closed", "current")
	applyAt(t, &state, now.Add(time.Minute), event("new-start", now.Add(time.Minute), storeStarted))
	wantState(t, &state, now.Add(4*time.Minute), 21, "closed", "unreconciled")
}

func TestRestartRestoresOpenAndDeduplicatesThePhysicalLogEntry(t *testing.T) {
	state := newCheckpoint(epoch)
	start := epoch.Add(15 * time.Second)
	applyAt(t, &state, start, starts(21, start)...)
	now := epoch.Add(6 * time.Minute)
	wantState(t, &state, now, 21, "open", "unreconciled")
	state.Last = now.UnixNano()
	body, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := decodeCheckpoint(body, now)
	if err != nil {
		t.Fatal(err)
	}
	applyAt(t, &restored, now, starts(21, start)...)
	wantState(t, &restored, now, 21, "open", "unreconciled")
}

func TestOldCountCannotBeAppliedAgainAfterJournalExpires(t *testing.T) {
	state := newCheckpoint(epoch)
	at := epoch.Add(time.Second)
	applyAt(t, &state, at, starts(21, at)...)
	now := epoch.Add(time.Hour)
	state.compact(now)
	if got := len(state.Lanes[other].Journal); got != 0 {
		t.Fatalf("expired journal length = %d", got)
	}
	applyAt(t, &state, now, starts(21, at)...)
	wantState(t, &state, now, 21, "closed", "unreconciled")
}

type memoryCheckpoint struct {
	mu         sync.Mutex
	generation int64
	body       []byte
}

func (m *memoryCheckpoint) replace(ctx context.Context, generation int64, body []byte) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.generation != generation {
		return 0, errConflict
	}
	m.generation++
	m.body = slices.Clone(body)
	return m.generation, nil
}

func TestSameGenerationWriterCannotAcknowledgeOrReport(t *testing.T) {
	ctx := context.Background()
	store := &memoryCheckpoint{generation: 1}
	now := epoch.Add(time.Minute)
	type outcome struct {
		ack, published bool
		err            error
	}
	results := make(chan outcome, 2)
	goWriter := func(id string) {
		var result outcome
		worker := evaluator{
			store: store, generation: 1, state: newCheckpoint(epoch),
			ack:  func(context.Context, []string) error { result.ack = true; return nil },
			emit: func(reading) error { result.published = true; return nil },
		}
		entry := event(id, epoch.Add(time.Second), storeStarted)
		result.err = worker.commit(ctx, now, []delivery{{ackID: id, event: &entry}}, nil)
		results <- result
	}
	go goWriter("writer-1")
	go goWriter("writer-2")
	wins, conflicts := 0, 0
	for range 2 {
		got := <-results
		switch {
		case got.err == nil && got.ack && got.published:
			wins++
		case errors.Is(got.err, errConflict) && !got.ack && !got.published:
			conflicts++
		default:
			t.Fatalf("writer outcome = %+v", got)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("%d wins and %d conflicts, want one of each", wins, conflicts)
	}
	state, err := decodeCheckpoint(store.body, now)
	if err != nil {
		t.Fatal(err)
	}
	wantState(t, &state, now, 1, "closed", "unreconciled")
}

func TestCanceledCheckpointHasNoAcknowledgmentOrOutput(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	stop()
	store := &memoryCheckpoint{generation: 1}
	worker := evaluator{
		store: store, generation: 1, state: newCheckpoint(epoch),
		ack:  func(context.Context, []string) error { t.Fatal("acknowledged a canceled checkpoint"); return nil },
		emit: func(reading) error { t.Fatal("reported a canceled checkpoint"); return nil },
	}
	entry := event("cancelled", epoch.Add(time.Second), storeStarted)
	if err := worker.commit(ctx, epoch.Add(time.Minute), []delivery{{ackID: "a", event: &entry}}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("commit = %v, want context canceled", err)
	}
	if store.generation != 1 {
		t.Fatalf("generation = %d, want original generation 1", store.generation)
	}
}
