package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

type streamMessageReads struct {
	nats.KeyValue
	js    nats.JetStreamContext
	owner *Client
}

func newStreamMessageReads(owner *Client, conn *nats.Conn, kv nats.KeyValue) (nats.KeyValue, error) {
	js, err := JetStreamOn(conn)
	if err != nil {
		return nil, fmt.Errorf("the stream message reads of KV bucket %s: %w", kv.Bucket(), err)
	}
	return streamMessageReads{KeyValue: kv, js: js, owner: owner}, nil
}

// ReadingFromLeader is kv with every read of a key sent to the bucket's stream leader, as a handle
// of a client that asked for stream message reads reads (WithStreamMessageReads): its Get and
// GetRevision (streamMessageReads), and so CreateWithin's read of a key's delete marker
// (readsFromLeader, createFromLeader). It is for one bucket whose create over a marker a copy
// behind the leader would answer wrongly, without moving the rest of its client's reads to the
// leader: a copy that has not applied a delete made moments before answers the value deleted, so a
// create over that delete's marker would be refused as a write over a live key. The rest of kv's
// calls are kv's own. A handle that already reads from the leader is answered as it is.
func (kv KeyValue) ReadingFromLeader() (KeyValue, error) {
	if kv.readsFromLeader() {
		return kv, nil
	}
	if kv.streams == nil {
		return KeyValue{}, fmt.Errorf("KV bucket %s has no connection to read its stream's leader on", kv.Bucket())
	}
	legacy, err := newStreamMessageReads(kv.owner, kv.streams.Conn(), kv.legacy)
	if err != nil {
		return KeyValue{}, err
	}
	kv.legacy = legacy
	return kv, nil
}

// Get reads key's newest value with a stream message get.
func (kv streamMessageReads) Get(key string) (nats.KeyValueEntry, error) {
	entry, _, err := kv.read(key, 0)
	return entry, err
}

// GetRevision reads key at revision with a stream message get.
func (kv streamMessageReads) GetRevision(key string, revision uint64) (nats.KeyValueEntry, error) {
	entry, _, err := kv.read(key, revision)
	return entry, err
}

func (streamMessageReads) readsDirectly() bool { return false }

// Create writes value to key when the bucket holds no live value of it, as nats.go's Create does:
// a write at revision 0, and when that is refused, a write over the key's delete or purge marker
// at the marker's revision. A key whose newest message is a live value is refused with
// nats.ErrKeyExists beside the stream's "wrong last sequence" answer. A read of the marker that
// the grant refuses answers that refusal (ErrPublishDenied): without the read, a live value and a
// marker look the same.
func (kv streamMessageReads) Create(key string, value []byte) (uint64, error) {
	revision, err := kv.Update(key, value, 0)
	if err == nil {
		return revision, nil
	}
	_, marker, readErr := kv.read(key, 0)
	if errors.Is(readErr, ErrPublishDenied) {
		return 0, readErr
	}
	if marker > 0 {
		return kv.Update(key, value, marker)
	}
	if isWrongLastSequence(err) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return 0, err
}

func (kv streamMessageReads) read(key string, revision uint64) (nats.KeyValueEntry, uint64, error) {
	if !natsKeyValid(key) || strings.Contains(key, "..") {
		return nil, 0, nats.ErrInvalidKey
	}
	bucket := kv.Bucket()
	stream, subject := "KV_"+bucket, "$KV."+bucket+"."+key
	message, err := leaderGet(kv.owner, context.Background(), kv.owner.jetStreamWait(), stream, func(opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		if revision == 0 {
			message, err := kv.js.GetLastMsg(stream, subject, opt)
			eventline.APIError("streamMessageReads.read", "STREAM.MSG.GET", err)
			return message, err
		}
		message, err := kv.js.GetMsg(stream, revision, opt)
		eventline.APIError("streamMessageReads.read", "STREAM.MSG.GET", err)
		return message, err
	})
	if err == nil && revision != 0 && message.Subject != subject {
		return nil, 0, nats.ErrKeyNotFound
	}
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, 0, nats.ErrKeyNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	switch message.Header.Get(kvOperationHeader) {
	case kvDeleteMarker, kvPurgeMarker:
		return nil, message.Sequence, nats.ErrKeyNotFound
	}
	return leaderEntry{bucket: bucket, key: key, value: message.Data, revision: message.Sequence, created: message.Time}, 0, nil
}
