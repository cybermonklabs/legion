package secretstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// TestAnUnsetCallDeadlineIsTheDefault: main's writer options set no CallDeadline, and each store
// call must then be bounded by DefaultCallDeadline, 60 s, and say it as "60s". Control: a deadline
// a test sets bounds the call and is said as Go writes a duration that is not whole seconds.
func TestAnUnsetCallDeadlineIsTheDefault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		deadline secretstore.CallDeadline
		bound    time.Duration
		says     string
	}{
		{"unset, as main's", secretstore.WriterOptions{}.CallDeadline, secretstore.DefaultCallDeadline, "60s"},
		{"control: 300ms, as a test sets", secretstore.CallDeadline(300 * time.Millisecond), 300 * time.Millisecond, "300ms"},
		{"control: whole seconds", secretstore.CallDeadline(5 * time.Second), 5 * time.Second, "5s"},
	} {
		before := time.Now()
		ctx, cancel := c.deadline.Bound(context.Background())
		end, ok := ctx.Deadline()
		cancel()
		if !ok || end.Before(before.Add(c.bound)) || end.After(time.Now().Add(c.bound)) {
			t.Errorf("%s: Bound ends at %v (set %v), want %s from the call", c.name, end, ok, c.bound)
		}
		if got := c.deadline.String(); got != c.says {
			t.Errorf("%s: the deadline says %q, want %q", c.name, got, c.says)
		}
	}
}
