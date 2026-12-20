package graphcensus

import (
	"slices"
	"testing"
	"time"
)

// TestTheBackfillHorizonPollKeepsItsSchedule: a backfill that finds a writer of the event log still
// open from before its mark (recordBackfillHorizon) waits 10 ms before it reads the writers again,
// twice as long before each reading after it, and 250 ms before every reading once the doubling
// reaches it, read as recordBackfillHorizon reads it: backfillHorizonBackoff's Next of nothing,
// then Next of the wait it last used.
func TestTheBackfillHorizonPollKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond,
		160 * time.Millisecond, 250 * time.Millisecond, 250 * time.Millisecond,
	}
	var got []time.Duration
	for wait := backfillHorizonBackoff.Next(0); len(got) < len(want); wait = backfillHorizonBackoff.Next(wait) {
		got = append(got, wait)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a backfill's waits between its readings of the event log's writers = %v, want %v", got, want)
	}
}
