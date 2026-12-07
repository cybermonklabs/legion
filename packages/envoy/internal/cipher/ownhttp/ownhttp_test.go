package ownhttp

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/tlsalert/tlsalerttest"
)

// TestATLSAlertReadsAsTheUpstreamAnswering: a call that met a real TLS alert over TCP - the
// upstream's own, or the one this side sent on a record it could not take - names the upstream as
// having answered, since Go's TLS client returns the alert as a *net.OpError a dial's failure is
// also one of. Control: a refused dial is still an upstream that could not be reached.
func TestATLSAlertReadsAsTheUpstreamAnswering(t *testing.T) {
	for _, row := range []struct{ name, addr, want string }{
		{"the upstream's TLS alert", tlsalerttest.Remote(t), "answered, but the TLS exchange failed"},
		{"this side's TLS alert on a record it could not take", tlsalerttest.Local(t), "answered, but the TLS exchange failed"},
		{"control: a refused dial", testport.Refused(t), "could not be reached"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := tlsalerttest.Get(t, row.addr)
			if got := Failure(context.Background(), err); got != row.want {
				t.Fatalf("Failure(%v) = %q, want %q", err, got, row.want)
			}
		})
	}
}

// TestTransportFailureNamesATimedOutReadInEitherShape holds Failure's timeout rule to both shapes
// net/http gives one read that timed out, picked by a race between its read and write loops: the
// read's own error directly under the client's *url.Error, or that error wrapped first by the read
// loop as "readLoopPeekFailLocked: %w". *url.Error's own Timeout asks only the error it directly
// wraps, so a rule that stops at it misses the second shape and names it "could not be reached"
// instead.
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
			if got := Failure(context.Background(), row.err); got != "did not answer in time" {
				t.Fatalf("Failure(%v) = %q, want %q", row.err, got, "did not answer in time")
			}
		})
	}
}
