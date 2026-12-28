package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// unansweredReadRest is how long KeptExpiryReader.Next asks nothing after a read that had no answer.
const unansweredReadRest = 30 * time.Second

// KeptExpiryReader reads the expiry notices of every role's kept lane (KeptExpiredSubject) from the
// notification stream, on a client of its own (Connect), which owns no stream: the reader behind
// envoybus.KeptExpiries. One goroutine reads at a time.
type KeptExpiryReader struct {
	client    *Client
	clock     clock.Clock
	restUntil time.Time
}

// ConnectKeptExpiryReader makes the reader's client with options, as Connect makes it.
func ConnectKeptExpiryReader(urls []string, options ...ConnectOption) (*KeptExpiryReader, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &KeptExpiryReader{client: client, clock: clock.Real()}, nil
}

// Next reads the first expiry notice the stream holds at or after sequence, with NextStoredMessage's
// answer and errors: nats.ErrMsgNotFound past the last notice, and nats.ErrConnectionClosed once
// Close has run. It never waits for a connection, since its caller shares a loop with other work:
// while the reader has none, and when a read's own is lost, it answers nats.ErrDisconnected at once.
// So it does for unansweredReadRest after a read that had no answer, whether ctx's deadline or the
// loss of its connection ended it, and on a new connection too: a server can greet each one and then
// answer nothing, and the client drops such a connection within seconds.
func (r *KeptExpiryReader) Next(ctx context.Context, sequence uint64) (StoredMessage, error) {
	if !r.client.Connected() || r.clock.Now().Before(r.restUntil) {
		return StoredMessage{}, r.noConnection()
	}
	stored, err := r.client.NextStoredMessage(WithLockHeld(ctx), KeptExpiredSubjectPrefix+">", sequence)
	lost := errors.Is(err, ErrRequestLostWithConnection)
	if lost || err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.restUntil = r.clock.Now().Add(unansweredReadRest)
	}
	if lost {
		return StoredMessage{}, r.noConnection()
	}
	return stored, err
}

func (r *KeptExpiryReader) noConnection() error {
	if r.client.stopped() {
		return nats.ErrConnectionClosed
	}
	return nats.ErrDisconnected
}

// Close stops the reader's client and closes its connection.
func (r *KeptExpiryReader) Close() {
	r.client.Close()
}
