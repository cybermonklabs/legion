package acpclient

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Each call returns when its ctx ends, also where the agent has stopped reading its input, so that
// a caller can give up on such an agent.
func TestACallReturnsWhereTheAgentStoppedReading(t *testing.T) {
	t.Parallel()
	for method, call := range everyCall() {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			c, a := connect(t, everything(), steeringMeta(t), newRecorder())
			s := newSession(t, c, a, "ses-1", "")
			// Ends the scripted agent's reader, and nothing else reads.
			_ = a.conn.SetReadDeadline(time.Now())

			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- call(ctx, c, s) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the call = %v, want context.DeadlineExceeded", err)
				}
			case <-time.After(wait):
				t.Fatalf("the call still waited %s after its ctx had ended", wait)
			}
		})
	}
}
