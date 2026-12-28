package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// unansweredReadRest is how long KeptExpiryReader.Next asks a connection nothing after a read on it
// had no answer.
const unansweredReadRest = 30 * time.Second

// KeptExpiryReader reads the expiry notices of every role's kept lane (KeptExpiredSubject) from the
// notification stream, on a client of its own (Connect), which owns no stream: the reader behind
// envoybus.KeptExpiries. One goroutine reads at a time.
type KeptExpiryReader struct {
	client       *Client
	clock        clock.Clock
	unanswered   <-chan struct{}
	unansweredAt time.Time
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
// A connection that left a read unanswered until ctx's deadline counts as none until it changes, or
// for unansweredReadRest, so a silent one holds the caller for one read.
func (r *KeptExpiryReader) Next(ctx context.Context, sequence uint64) (StoredMessage, error) {
	changed := r.client.ConnectionChanged()
	if !r.client.Connected() || r.unanswered == changed && r.clock.Now().Sub(r.unansweredAt) < unansweredReadRest {
		return StoredMessage{}, r.noConnection()
	}
	stored, err := r.client.NextStoredMessage(WithLockHeld(ctx), KeptExpiredSubjectPrefix+">", sequence)
	switch {
	case errors.Is(err, ErrRequestLostWithConnection):
		return StoredMessage{}, r.noConnection()
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		r.unanswered, r.unansweredAt = changed, r.clock.Now()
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
