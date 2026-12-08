package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnInProcessResendThatWaitsOutAReconnectNamesIt drives publishPastInProcess with a send the
// stream refuses as in process and a resend that waits for the connection until the caller's
// context ends, as bus.PublishStoredAck answers then (bus.ErrReconnecting with ctx's error). The
// call's error is still the earlier attempt's, carries the refusal, and names the reconnect, so the
// route's 503 maybe_stored says the bus was reconnecting rather than only that the budget ended.
// The pause between the two sends (inProcessPause) runs on a fake clock the row moves past it once
// the call has armed it there, so the resend comes when the row moves the clock and never after a
// span of the machine's clock; the call runs on a goroutine of its own and its end is received
// through the shared wait.
func TestAnInProcessResendThatWaitsOutAReconnectNamesIt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refusal := fmt.Errorf("publish notifications.team.x: %w", bus.ErrDuplicateInProcess)
	clk := clocktest.New(time.Now())
	sends := 0
	done := make(chan error, 1)
	go func() {
		_, err := publishPastInProcess(ctx, clk, func() (bus.StoredAck, error) {
			sends++
			if sends == 1 {
				return bus.StoredAck{}, refusal
			}
			cancel()
			return bus.StoredAck{}, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, ctx.Err())
		})
		done <- err
	}()
	// After the refusal the call pauses inProcessPause on its clock before it sends again: the
	// pause is armed there, and the call sends nothing more until the row moves the clock past it.
	at := clk.Now().Add(inProcessPause)
	paused := testwait.Until(t, fmt.Sprintf("the call to arm its pause of %s after the stream refused its send as in process, or to end", inProcessPause), func() (bool, bool) {
		if len(done) > 0 {
			return false, true
		}
		return true, slices.Contains(clk.Armed(), at)
	})
	if !paused {
		t.Fatalf("the call ended after the stream refused its send as in process with no pause of %s armed on its clock (armed: %v)", inProcessPause, clk.Armed())
	}
	clk.Advance(inProcessPause)
	err := testwait.Receive(t, "the call to end once its resend waited out the reconnect", done)
	if sends != 2 {
		t.Fatalf("the call sent %d times, want 2: the refused send and the resend", sends)
	}
	if !earlierAttemptInProcess(err) {
		t.Fatalf("err = %v, want it to wrap errEarlierAttemptInProcess", err)
	}
	if !errors.Is(err, bus.ErrDuplicateInProcess) {
		t.Errorf("err = %v, want it to carry the stream's in-process refusal", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want it to carry the context's end", err)
	}
	if !errors.Is(err, bus.ErrReconnecting) {
		t.Errorf("err = %v, want it to name the reconnect the resend waited out (bus.ErrReconnecting)", err)
	}
}
