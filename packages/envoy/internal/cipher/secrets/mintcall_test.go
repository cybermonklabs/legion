package secrets

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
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

// A request that went out and got no answer must not count as one GitHub refused: GitHub may hold its
// token. One that GitHub answered 201 counts as granted, also where the rest of the answer was lost.
func TestInstallationRequestTellsALostAnswerFromARefusal(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		want InstallationRequest
	}{
		{"granted", nil, InstallationIssued},
		{"granted, the answer cut short", &mintTransportError{sent: true, read: true, status: http.StatusCreated}, InstallationIssued},
		{"granted, the answer too long", &mintOversizeError{status: http.StatusCreated}, InstallationIssued},
		{"refused", &mintStatusError{code: http.StatusForbidden}, InstallationRefused},
		{"refused, the answer cut short", &mintTransportError{sent: true, read: true, status: http.StatusForbidden}, InstallationRefused},
		{"never sent", &mintTransportError{}, InstallationRefused},
		{"sent and not answered", &mintTransportError{sent: true}, InstallationUncertain},
		{"a server error", &mintStatusError{code: http.StatusBadGateway}, InstallationUncertain},
		{"a time-out in front of GitHub", &mintStatusError{code: http.StatusRequestTimeout}, InstallationUncertain},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := row.err
			if err != nil {
				err = &attemptsError{err: err, attempts: 1}
			}
			if got := installationRequest(err); got != row.want {
				t.Fatalf("installationRequest(%v) = %d, want %d", row.err, got, row.want)
			}
		})
	}
}
