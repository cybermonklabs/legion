package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// ErrStreamMissing is the start check's answer for a server that holds no notification stream
// (StreamPresent): no serving program makes or changes a stream, and no serving grant allows it, so
// a start waits for nothing it could repair. The provisioning step makes the stream.
var ErrStreamMissing = errors.New("no serving program makes the stream: the provisioning step does (envoy-infra topology apply)")

// StreamPresent is the one start check of every serving program on the notification stream: it
// reads the stream's info within timeout on client and answers nil when the server holds it. A
// stream the server does not hold is refused naming it, wrapping ErrStreamMissing. A read that
// failed otherwise is refused naming the stream and the connection's last error, which is the
// server's refusal when the grant did not let the program read the answer: a subscription to its
// own inboxes refused names the inbox prefix there. Both errors are wrapped, so a start's wait
// (WithStartCheck, WithCredentialWait) finds a refusal of the credential in either: the read's own
// refusal (ErrPublishDenied), or an authorization violation the connection met while the read
// waited, as when the server took the user away, which reaches the read only as the connection's
// last error beside a closed connection or a timeout.
//
// The read's deadline is armed on c and shown to nats.go as one it can read
// (clock.WithShownTimeout): on the process's clock it is the deadline itself, and on a test's fake,
// which keeps its own to itself, one that bounds nothing, so the read ends where the test moves the
// fake.
//
// envoy-listener runs it through WithStartCheck in every mode (cmd/listener's connectListenerBus),
// and envoy-dispatch's server once its background connection is up, where only ErrStreamMissing
// ends the start (cmd/dispatch's readTopologyAtStart).
func StreamPresent(client *Client, c clock.Timeouts, timeout time.Duration) error {
	ctx, cancel := clock.WithShownTimeout(c, context.Background(), timeout)
	defer cancel()
	_, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nats.ErrStreamNotFound):
		return fmt.Errorf("the server holds no %s stream: %w", Stream, ErrStreamMissing)
	}
	if last := client.Connection().LastError(); last != nil {
		return fmt.Errorf("read the %s stream: %w (the connection's last error: %w)", Stream, err, last)
	}
	return fmt.Errorf("read the %s stream: %w", Stream, err)
}
