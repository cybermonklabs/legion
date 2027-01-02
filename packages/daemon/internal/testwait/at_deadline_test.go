package testwait

import (
	"context"
	"testing"
	"time"
)

func TestAtDeadlineReadsTheEndThatContextGave(t *testing.T) {
	t.Parallel()
	margin := Margin()
	atDeadline := Context(namedDeadline{t, time.Now().Add(margin + time.Minute)})
	shorter, cancel := context.WithTimeout(atDeadline, time.Second)
	t.Cleanup(cancel)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{name: "a Context that ends at the binary's deadline less Margin", ctx: atDeadline, want: true},
		{name: "a Context that ends at its own span", ctx: Context(namedDeadline{t, time.Now().Add(margin + time.Hour)})},
		{name: "a shorter timeout derived from a Context that ends at the deadline", ctx: shorter},
		{name: "a context with no deadline derived from that Context", ctx: context.WithoutCancel(atDeadline)},
		{name: "a context that Context did not make", ctx: context.Background()},
	} {
		got, ok := AtDeadline(tc.ctx)
		if ok != tc.want || (ok && got != margin) {
			t.Errorf("AtDeadline of %s = %s, %t; want %t, with margin %s when true", tc.name, got, ok, tc.want, margin)
		}
	}
}
