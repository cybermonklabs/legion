package store

import (
	"slices"
	"testing"
	"time"
)

// TestTheMigrationLockPollKeepsItsSchedule: a boot that finds the migration key held by another
// runner (lockMigrations) sleeps 50 ms before its second try, twice as long before each try after
// it, and 1 s before every try once the doubling reaches it, read as lockMigrations reads it:
// migrationLockBackoff's Next of nothing, then Next of the pause it last took.
func TestTheMigrationLockPollKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond,
		800 * time.Millisecond, time.Second, time.Second,
	}
	var got []time.Duration
	for pause := migrationLockBackoff.Next(0); len(got) < len(want); pause = migrationLockBackoff.Next(pause) {
		got = append(got, pause)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("a boot's pauses between its tries for the migration key = %v, want %v", got, want)
	}
}
