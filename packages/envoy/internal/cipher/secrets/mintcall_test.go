package secrets

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestTransportFailureNamesEachClassAndNoneOfTheErrorsText(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-upstream-text-5f1a"
	leak := errors.New(marker)
	post := func(err error) error { return &url.Error{Op: "Post", URL: "https://api.github.com/x", Err: err} }
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"a host that does not resolve", post(&net.DNSError{Err: marker, Name: "api.github.com"}), "could not be resolved"},
		{"a certificate that fails verification", post(&tls.CertificateVerificationError{Err: leak}), "failed its TLS handshake"},
		{"a first record that is not TLS", post(tls.RecordHeaderError{Msg: marker}), "failed its TLS handshake"},
		{"an answer cut short", post(fmt.Errorf("%s: %w", marker, io.ErrUnexpectedEOF)), "ended its answer early"},
		{"a refused dial", post(&net.OpError{Op: "dial", Net: "tcp", Err: leak}), "could not be reached"},
		{"a caller that left", post(fmt.Errorf("%w: %w", context.Canceled, leak)), "was cancelled before it answered"},
		{"any other failure", post(leak), "gave no usable HTTP answer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := TransportFailure(context.Background(), row.err)
			if strings.Contains(got, marker) {
				t.Fatalf("TransportFailure(%v) = %q, which carries the error's own text", row.err, got)
			}
			if got != row.want {
				t.Fatalf("TransportFailure(%v) = %q, want %q", row.err, got, row.want)
			}
		})
	}
}

func TestABoundWithNoWaitArmLiesItsLengthAfterTheCall(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	began := time.Now()
	ctx, cancel := WaitArm(nil).within(t.Context(), bound)
	defer cancel()
	if end, bounded := ctx.Deadline(); !bounded || end.Before(began.Add(bound)) || end.After(time.Now().Add(bound)) {
		t.Fatalf("with no arm the bound ends at %v (bounded %t), want %s after its call", end, bounded, bound)
	}
}
