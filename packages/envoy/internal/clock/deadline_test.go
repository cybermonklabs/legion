package clock_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// A deadline's written form is a moment in RFC 3339 with its nanoseconds, none for no end, and
// empty for the zero value, production's; a bounded deadline at the zero time, which would read
// as production's duration, cannot be made.
func TestADeadlineIsWrittenInItsForm(t *testing.T) {
	for _, row := range []struct {
		deadline clock.Deadline
		want     string
	}{
		{clock.DeadlineAt(time.Date(2026, time.November, 24, 12, 0, 0, 123456789, time.UTC), true), "2026-11-24T12:00:00.123456789Z"},
		{clock.DeadlineAt(time.Time{}, false), "none"},
		{clock.Deadline{}, ""},
	} {
		if written := row.deadline.String(); written != row.want {
			t.Errorf("a deadline is written %q, want %q", written, row.want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("DeadlineAt(the zero time, bounded) made a deadline, want a panic")
		}
	}()
	clock.DeadlineAt(time.Time{}, true)
}
