package secretstore_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

// If this test fails because it is brittle, delete it.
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
