package natsauth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestUnreachableClassifiesEachErrorShape(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		want bool
	}{
		{"nats.ErrNoServers, connection refused reduces to this", nats.ErrNoServers, true},
		{"a dial the network refused",
			&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, true},
		{"a dial that timed out",
			&net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{"a host that does not resolve, net.Dial's own *net.OpError wrapping a DNS failure",
			&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "nats.invalid", IsNotFound: true}}, true},
		{"a request made while the connection is cut, refused at once by the empty reconnect buffer",
			fmt.Errorf("open ENVOY_NOTIFICATIONS: %w", nats.ErrReconnectBufExceeded), true},
		{"a read of the server's version that found the connection not connected within its wait",
			fmt.Errorf("open the intake consumers: %w: it reported no server version within the wait (%w)", natsversion.ErrNotConnected, context.DeadlineExceeded), true},
		{"a NATS permission violation — a refused grant", nats.ErrPermissionViolation, false},
		{"a NATS authorization violation — a misconfigured nkey user", nats.ErrAuthorization, false},
		{"a bare context.DeadlineExceeded: refused by design, since an innocent slow JetStream call " +
			"and a silently refused one produce the same shape and this package cannot tell them apart",
			context.DeadlineExceeded, false},
		{"a *url.Error satisfying net.Error only through its wrapped Timeout()/Temporary(), never matched by type",
			&url.Error{Op: "Get", URL: "https://dispatch.invalid", Err: os.ErrDeadlineExceeded}, false},
		{"a bare EOF during the handshake: ambiguous, not evidenced, exits by default", io.EOF, false},
		{"no responders for a JetStream request: ambiguous (disabled vs. still starting), exits by default",
			errors.New("nats: no responders available for request"), false},
		{"a plain error with no recognized shape at all", errors.New("boom"), false},
		{"a TLS alert the server sent", &net.OpError{Op: "remote error", Err: errors.New("tls: certificate required")}, false},
		{"a TLS alert the client sent itself, on a handshake answer it could not take",
			&net.OpError{Op: "local error", Err: errors.New("tls: unexpected message")}, false},
		{"a TLS alert behind a refused dial, joined as WithLastError joins a closed connection's last error",
			fmt.Errorf("%w (the NATS connection's last error: %w)",
				&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
				&net.OpError{Op: "remote error", Err: errors.New("tls: certificate required")}), false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := natsauth.Unreachable(testCase.err); got != testCase.want {
				t.Fatalf("Unreachable(%v) = %t, want %t", testCase.err, got, testCase.want)
			}
		})
	}
}

func TestWithLastErrorNamesAPermissionViolationOnceTheConnectionIsClosed(t *testing.T) {
	refused := make(chan struct{}, 1)
	url := fakeServer(t, "-ERR 'Permissions Violation for Publish to \"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS\"'\r\n")
	conn, err := natsauth.Connect([]string{url}, "", t.Name(), nats.Timeout(5*time.Second),
		natsauth.LogEvents(slog.New(slog.NewTextHandler(io.Discard, nil))),
		signalled(refused, make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	select {
	case <-refused:
	case <-time.After(5 * time.Second):
		t.Fatal("the server's permission violation was never processed")
	}

	blocked := context.DeadlineExceeded

	conn.Close()
	named := natsauth.WithLastError(blocked, conn)
	if !errors.Is(named, nats.ErrPermissionViolation) {
		t.Fatalf("WithLastError(%v, conn) = %v; want it to wrap nats.ErrPermissionViolation once conn is closed", blocked, named)
	}
	if natsauth.Unreachable(named) {
		t.Fatalf("Unreachable(%v) = true; a permission violation must refuse the boot loud, not wait forever", named)
	}
}

func TestConnectAgainstAClosedPortReturnsAnErrorUnreachableAccepts(t *testing.T) {
	addr := testport.Refused(t)

	_, err := natsauth.Connect([]string{"nats://" + addr}, "", t.Name(), nats.Timeout(500*time.Millisecond))
	if err == nil {
		t.Fatal("Connect against a closed port must fail")
	}
	if !natsauth.Unreachable(err) {
		t.Fatalf("Unreachable(%v) = false; a closed port is exactly the shape the boot gate must wait out", err)
	}
}

func TestAServerThatNeverAnswersTheTLSHandshakeIsUnreachable(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ended := make(chan error, 1)
	go func() {
		_, err := natsauth.Connect([]string{"wss://" + listener.Addr().String()}, "", t.Name(), nats.Timeout(100*time.Millisecond))
		ended <- err
	}()
	if err := testwait.Receive(t, "the connect to end at its timeout", ended); !natsauth.Unreachable(err) {
		t.Fatalf("the connect ended with %v, want a server it could not reach", err)
	}
}
