package cireconcile

import (
	"slices"
	"testing"
	"time"
)

// TestTheVerifyAndUnrecordedRetriesKeepTheirSchedules: a head the verify loop fails to read is
// left 1 minute after the first failed answer of an episode, twice as long after each failed
// answer after it, and 8 minutes after every one once the doubling reaches it; a head whose reads
// leave no record that carries it is read again 10 minutes after the first such read, doubling to
// 6 hours. Each is read as the loop reads it: verifyBackoff's and unrecordedBackoff's Ceiling of
// the failures, or the reads, in a row, from the first.
func TestTheVerifyAndUnrecordedRetriesKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waits   func(attempt int) time.Duration
		want    []time.Duration
		meaning string
	}{
		{
			name:    "a failed verify read",
			waits:   verifyBackoff.Ceiling,
			want:    []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 8 * time.Minute},
			meaning: "the verify loop's waits after failed answers in a row",
		},
		{
			name:  "a read that left no record",
			waits: unrecordedBackoff.Ceiling,
			want: []time.Duration{
				10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute,
				320 * time.Minute, 6 * time.Hour, 6 * time.Hour,
			},
			meaning: "the pass's waits after reads in a row that left no record carrying the head",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for attempt := 1; len(got) < len(row.want); attempt++ {
				got = append(got, row.waits(attempt))
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("%s = %v, want %v", row.meaning, got, row.want)
			}
		})
	}
}
