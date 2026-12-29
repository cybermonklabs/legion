package hold_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestTheAskOfAHangingDispatchEndsAtTheGatesStatedBounds(t *testing.T) {
	t.Run("with no deadline of the caller's, three seconds on", func(t *testing.T) {
		url, calls, _ := stalling(t)
		r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t), askingOn(clocktest.New(rigStart)))
		err := r.askEndsAfter(t, "the ask of a Dispatch that never answers, three seconds on", 3*time.Second, calls,
			func() <-chan error { return r.checking(t.Context(), ada) })
		if err != nil {
			t.Fatalf("Check(%s) against a Dispatch that never answers, with no answer kept = %v, want nil, served unchecked", ada, err)
		}
	})
	t.Run("with the callout's 1.5 s deadline, 700 ms before it", func(t *testing.T) {
		url, calls, _ := stalling(t)
		r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t), askingOn(clocktest.New(rigStart.AddDate(100, 0, 0))))
		ctx, cancel := context.WithDeadline(t.Context(), r.ask.Now().Add(1500*time.Millisecond))
		defer cancel()
		err := r.askEndsAfter(t, "the ask of a Dispatch that never answers, 700 ms before the caller's 1.5 s deadline", 800*time.Millisecond, calls,
			func() <-chan error { return r.checking(ctx, ada) })
		if err != nil {
			t.Fatalf("Check(%s) against a Dispatch that never answers, under a 1.5 s deadline = %v, want nil, served unchecked", ada, err)
		}
	})
}

func TestHoldTimingScaleShortensTheAskAndReadReserve(t *testing.T) {
	const timingScale = 10
	const caller = 150 * time.Millisecond
	for _, row := range []struct {
		name   string
		caller time.Duration
		ask    time.Duration
	}{
		{name: "no caller deadline", ask: hold.AskTimeout / timingScale},
		{name: "leaves the caller a read reserve", caller: caller, ask: caller - 2*hold.ReadReserve/timingScale},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.ask <= 0 {
				t.Fatalf("the row leaves the ask %v; give the caller more than the scaled read reserve", row.ask)
			}
			url, calls, _ := stalling(t)
			r := newRig(url, projectaccesstest.StaticAccount("token"), storetest.Open(t),
				askingOn(clocktest.New(rigStart.AddDate(100, 0, 0))),
				func(_ *rig, cfg *hold.Config) { cfg.TimingScale = timingScale })
			ctx := t.Context()
			if row.caller != 0 {
				bounded, cancel := context.WithDeadline(ctx, r.ask.Now().Add(row.caller))
				defer cancel()
				ctx = bounded
			}
			if err := r.askEndsAfter(t, row.name, row.ask, calls, func() <-chan error { return r.checking(ctx, ada) }); err != nil {
				t.Fatalf("hold check with no saved answer = %v, want nil, served unchecked", err)
			}
		})
	}
}
