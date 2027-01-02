package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

// KeyReader reads single keys of one bucket on the connection its client served with when it was
// opened. It gives no connection, JetStream context, subscription or KeyValue.
type KeyReader struct {
	client *Client
	js     nats.JetStreamContext
	kv     KeyValue
}

// Current reports whether the client still serves with the connection the reader was opened on. A
// nil reader is not current.
func (r *KeyReader) Current() bool {
	return r != nil && r.client.JS() == r.js
}

// Get is KeyValue.Get.
func (r *KeyReader) Get(key string) (nats.KeyValueEntry, error) {
	return r.kv.Get(key)
}

// OpenKeyReader opens bucket, which must exist, on the client's connection (OpenKeyValue).
func (c *Client) OpenKeyReader(ctx context.Context, bucket string) (*KeyReader, error) {
	c.mu.Lock()
	js, conn := c.js, c.Conn
	c.mu.Unlock()
	kv, err := OpenKeyValue(ctx, conn, js, bucket)
	if err != nil {
		return nil, err
	}
	return &KeyReader{client: c, js: js, kv: kv}, nil
}

// BoundKeyRead is BoundedOnConnection for read, a read of one key through a KeyReader that read
// can open itself.
func (c *Client) BoundKeyRead(ctx context.Context, read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, bool, error) {
	return BoundedOnConnection(ctx, c, read)
}

// OpenKeyReader is Client.OpenKeyReader on the reply path's connection.
func (rp *ReplyPath) OpenKeyReader(ctx context.Context, bucket string) (*KeyReader, error) {
	return rp.client.OpenKeyReader(ctx, bucket)
}

// BoundKeyRead is Client.BoundKeyRead on the reply path's connection.
func (rp *ReplyPath) BoundKeyRead(ctx context.Context, read func() (nats.KeyValueEntry, error)) (nats.KeyValueEntry, bool, error) {
	return rp.client.BoundKeyRead(ctx, read)
}

// NextStoredMessage is Client.NextStoredMessage on the reply path's connection.
func (rp *ReplyPath) NextStoredMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return rp.client.NextStoredMessage(ctx, subject, seq)
}

// StoredMessageAt is Client.StoredMessageAt on the reply path's connection.
func (rp *ReplyPath) StoredMessageAt(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return rp.client.StoredMessageAt(ctx, subject, seq)
}

// NextKeptMessage is Client.NextKeptMessage on the reply path's connection.
func (rp *ReplyPath) NextKeptMessage(ctx context.Context, subject string, after uint64, searched KeptSearch) (StoredMessage, KeptSearch, error) {
	return rp.client.NextKeptMessage(ctx, subject, after, searched)
}

// ReadKeptRoleCursor is Client.ReadKeptRoleCursor on the reply path's connection.
func (rp *ReplyPath) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return rp.client.ReadKeptRoleCursor(ctx, role)
}

// ReadStoredMessageAt is Client.ReadStoredMessageAt on the reply path's connection.
func (rp *ReplyPath) ReadStoredMessageAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	return rp.client.ReadStoredMessageAt(ctx, seq)
}

// StreamEnd is Client.StreamEnd on the reply path's connection.
func (rp *ReplyPath) StreamEnd(ctx context.Context) (string, uint64, uint64, time.Time, error) {
	return rp.client.StreamEnd(ctx)
}

// TakeKeptNotices is Client.TakeKeptNotices on the reply path's connection.
func (rp *ReplyPath) TakeKeptNotices(ctx context.Context, max int) ([]CIMessage, error) {
	return rp.client.TakeKeptNotices(ctx, max)
}

// EnsureKeptNoticesDurable is Client.EnsureKeptNoticesDurable on the reply path's connection.
func (rp *ReplyPath) EnsureKeptNoticesDurable(ctx context.Context) error {
	return rp.client.EnsureKeptNoticesDurable(ctx)
}

// TakeKeptExpired is Client.TakeKeptExpired on the reply path's connection.
func (rp *ReplyPath) TakeKeptExpired(ctx context.Context, max int) ([]CIMessage, error) {
	return rp.client.TakeKeptExpired(ctx, max)
}

// EnsureKeptExpiredDurable is Client.EnsureKeptExpiredDurable on the reply path's connection.
func (rp *ReplyPath) EnsureKeptExpiredDurable(ctx context.Context) error {
	return rp.client.EnsureKeptExpiredDurable(ctx)
}

// StreamID is Client.StreamID on the reply path's connection.
func (rp *ReplyPath) StreamID(ctx context.Context) (string, error) {
	return rp.client.StreamID(ctx)
}
