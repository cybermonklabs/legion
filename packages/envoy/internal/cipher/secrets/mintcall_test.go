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
