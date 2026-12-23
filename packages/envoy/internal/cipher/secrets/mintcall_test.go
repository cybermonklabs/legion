package secrets

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"
)

// TestTransportFailureNamesATimedOutReadInEitherShape holds TransportFailure's timeout rule to
// both shapes net/http gives one read that timed out, picked by a race between its read and write
// loops: the read's own error directly under the client's *url.Error, or that error wrapped first
// by the read loop as "readLoopPeekFailLocked: %w". *url.Error's own Timeout asks only the error
// it directly wraps, so a rule that stops at it misses the second shape and names it
// "could not be reached" instead.
func TestTransportFailureNamesATimedOutReadInEitherShape(t *testing.T) {
	read := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, row := range []struct {
		name string
		err  error
	}{
		{"the read's own error", &url.Error{Op: "Post", URL: "https://api.github.com/x", Err: read}},
		{"the read's error wrapped by the transport's read loop", &url.Error{Op: "Post", URL: "https://api.github.com/x",
			Err: fmt.Errorf("readLoopPeekFailLocked: %w", read)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := TransportFailure(context.Background(), row.err); got != "did not answer in time" {
				t.Fatalf("TransportFailure(%v) = %q, want %q", row.err, got, "did not answer in time")
			}
		})
	}
}
