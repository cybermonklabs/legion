package bus

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

const unansweredReadRest = 30 * time.Second

// KeptExpiryReader reads the expiry notices of every role's kept lane (KeptExpiredSubject) from the
// notification stream, on a client of its own (Connect), which owns no stream: the reader behind
// envoybus.KeptExpiries. One goroutine calls Next at a time.
type KeptExpiryReader struct {
	client    *Client
	clock     clock.Clock
	restUntil time.Time
	reading   chan struct{}
}

// ConnectKeptExpiryReader makes the reader's client with options, as Connect makes it.
func ConnectKeptExpiryReader(urls []string, options ...ConnectOption) (*KeptExpiryReader, error) {
	client, err := Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &KeptExpiryReader{client: client, clock: clock.Real(), reading: make(chan struct{}, 1)}, nil
}

// Next reads the first expiry notice the stream holds at or after sequence, with NextStoredMessage's
// answer and errors: nats.ErrMsgNotFound past the last notice, and nats.ErrConnectionClosed once
// Close has run. The notice's MsgID is the Nats-Msg-Id the server reads in its header block, which
// nats.go's decoder trims, and loses in a block it refuses.
//
// Its caller shares a loop with other work, so Next never waits for a connection, and never past
// ctx, whose own error it then answers. While the reader has no connection, and when a read's own is
// lost, it answers nats.ErrDisconnected at once. So it does for unansweredReadRest after a read that
// ended with no answer of the stream, on a new connection too: a server can greet each one and then
// answer nothing, and the client drops such a connection within seconds.
//
// The read runs on a goroutine of its own, because nats.go holds a connection's lock while it dials,
// for its whole connect timeout at a server that accepts and stays silent, and no context ends a
// wait for that lock. Next leaves such a read behind at ctx's end and drops what it answers later.
// No other read starts beside it.
func (r *KeptExpiryReader) Next(ctx context.Context, sequence uint64) (StoredMessage, error) {
	if !r.client.Connected() || r.clock.Now().Before(r.restUntil) {
		return StoredMessage{}, r.noConnection()
	}
	stored, err := r.read(ctx, sequence)
	if answeredByStream(err) {
		return stored, err
	}
	r.restUntil = r.clock.Now().Add(unansweredReadRest)
	switch {
	case ctx.Err() != nil:
		return StoredMessage{}, ctx.Err()
	case errors.Is(err, ErrRequestLostWithConnection):
		return StoredMessage{}, r.noConnection()
	}
	return StoredMessage{}, err
}

func (r *KeptExpiryReader) read(ctx context.Context, sequence uint64) (StoredMessage, error) {
	select {
	case r.reading <- struct{}{}:
	case <-ctx.Done():
		return StoredMessage{}, ctx.Err()
	}
	type answer struct {
		stored StoredMessage
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		defer func() { <-r.reading }()
		stored, err := r.client.NextStoredMessage(WithLockHeld(ctx), KeptExpiredSubjectPrefix+">", sequence)
		stored.MsgID = serverMsgID(stored.HeaderBlock)
		answers <- answer{stored, err}
	}()
	select {
	case read := <-answers:
		return read.stored, read.err
	case <-ctx.Done():
		return StoredMessage{}, ctx.Err()
	}
}

func answeredByStream(err error) bool {
	var refusal *nats.APIError
	return err == nil || errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, ErrUnreadableSubject) || errors.As(err, &refusal)
}

func serverMsgID(block []byte) string {
	_, value, _ := bytes.Cut(block, []byte("\r\n"+nats.MsgIdHdr+":"))
	id, _, _ := bytes.Cut(bytes.TrimLeft(value, " "), []byte("\r\n"))
	return string(id)
}

func (r *KeptExpiryReader) noConnection() error {
	if r.client.stopped() {
		return nats.ErrConnectionClosed
	}
	return nats.ErrDisconnected
}

// Close stops the reader's client, closes its connection and waits for a read that Next left behind.
func (r *KeptExpiryReader) Close() {
	r.client.Close()
	r.reading <- struct{}{}
	<-r.reading
}
