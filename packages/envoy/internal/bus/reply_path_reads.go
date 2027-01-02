package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// KeyReader reads keys of one bucket on the connection its client served with when it was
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

// GetFromLeader is KeyValue.GetFromLeader on the reader's connection.
func (r *KeyReader) GetFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return r.kv.GetFromLeader(ctx, key)
}

// ReadKeySnapshot visits the current values under keys until the watcher reports its initial
// snapshot complete. A canceled read, lost connection or callback error ends the snapshot.
func (r *KeyReader) ReadKeySnapshot(ctx context.Context, keys string, visit func(jetstream.KeyValueEntry) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	watch := watchBefore(r.client, r.kv.Conn())
	if !r.Current() || !lifeCurrent(watch.life) {
		return ErrRequestLostWithConnection
	}
	read, stop := watch.bound(ctx)
	defer stop()
	watcher, err := r.kv.WatchKeys(read, keys, jetstream.IgnoreDeletes())
	if err != nil {
		if cause := context.Cause(read); cause != nil {
			return cause
		}
		return err
	}
	defer func() { go r.kv.retireWatcher(watcher) }()
	updates := watcher.Updates()
	for {
		select {
		case <-read.Done():
			return context.Cause(read)
		case entry, open := <-updates:
			if cause := context.Cause(read); cause != nil {
				return cause
			}
			if !r.Current() || !lifeCurrent(watch.life) {
				return ErrRequestLostWithConnection
			}
			if !open {
				return fmt.Errorf("KV bucket %s watch closed before the initial snapshot", r.kv.Bucket())
			}
			if entry == nil {
				return nil
			}
			if err := visit(entry); err != nil {
				return err
			}
		}
	}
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

// FirstStoredMessageSince is Client.FirstStoredMessageSince on the reply path's connection.
func (rp *ReplyPath) FirstStoredMessageSince(ctx context.Context, subject string, since time.Time) (StoredMessage, error) {
	return rp.client.FirstStoredMessageSince(ctx, subject, since)
}

// TakeoverRecords is Client.TakeoverRecords on the reply path's connection.
func (rp *ReplyPath) TakeoverRecords(ctx context.Context, role string) ([]StoredTakeoverRecord, error) {
	return rp.client.TakeoverRecords(ctx, role)
}

// ReadControllerFeedReceipt is Client.ReadControllerFeedReceipt on the reply path's connection.
func (rp *ReplyPath) ReadControllerFeedReceipt(ctx context.Context, id ControllerFeedID) (ControllerFeedReceipt, time.Time, error) {
	return rp.client.ReadControllerFeedReceipt(ctx, id)
}

// NextKeptMessage is Client.NextKeptMessage on the reply path's connection.
func (rp *ReplyPath) NextKeptMessage(ctx context.Context, subject string, after uint64, searched KeptSearch) (StoredMessage, KeptSearch, error) {
	return rp.client.NextKeptMessage(ctx, subject, after, searched)
}

// ReadKeptRoleCursor is Client.ReadKeptRoleCursor on the reply path's connection.
func (rp *ReplyPath) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return rp.client.ReadKeptRoleCursor(ctx, role)
}

// ReadKeptClaim is Client.ReadKeptClaim on the reply path's connection.
func (rp *ReplyPath) ReadKeptClaim(ctx context.Context, cursor StoredKeptRoleCursor) (StoredMessage, error) {
	return rp.client.ReadKeptClaim(ctx, cursor)
}

// ReadKeptPredecessors is Client.ReadKeptPredecessors on the reply path's connection.
func (rp *ReplyPath) ReadKeptPredecessors(ctx context.Context, after uint64, candidate StoredMessage) ([]StoredMessage, error) {
	return rp.client.ReadKeptPredecessors(ctx, after, candidate)
}

// StreamID is Client.StreamID on the reply path's connection.
func (rp *ReplyPath) StreamID(ctx context.Context) (string, error) {
	return rp.client.StreamID(ctx)
}
