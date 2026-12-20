package textversions

import (
	"slices"
	"testing"
	"time"
)

// TestTheFillsFailureAndRereadWaitsKeepTheirSchedules: a serving fill (runner.fillUnder) whose
// passes keep failing waits 1 s after the first failed pass, twice as long after each one after
// it, and a minute after every one once the doubling reaches it; one whose passes keep finding
// the horizon held below an id a read of it saw waits 1 s, doubling to 8 s, before each read of it
// again. Each is read as fillUnder reads it: failRetryBackoff's and rereadBackoff's Next of
// nothing, then Next of the wait it last used.
func TestTheFillsFailureAndRereadWaitsKeepTheirSchedules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		waits   func(previous time.Duration) time.Duration
		want    []time.Duration
		meaning string
	}{
		{
			name:  "a failed pass",
			waits: failRetryBackoff.Next,
			want: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				32 * time.Second, time.Minute, time.Minute,
			},
			meaning: "a fill's waits after passes that failed",
		},
		{
			name:    "a horizon held below",
			waits:   rereadBackoff.Next,
			want:    []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second},
			meaning: "a fill's waits before it reads a held horizon again",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var got []time.Duration
			for wait := row.waits(0); len(got) < len(row.want); wait = row.waits(wait) {
				got = append(got, wait)
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("%s = %v, want %v", row.meaning, got, row.want)
			}
		})
	}
}
