package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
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

func (kv streamMessageReads) Get(key string) (nats.KeyValueEntry, error) {
	entry, _, err := kv.read(key, 0)
	return entry, err
}

func (kv streamMessageReads) GetRevision(key string, revision uint64) (nats.KeyValueEntry, error) {
	entry, _, err := kv.read(key, revision)
	return entry, err
}

func (streamMessageReads) readsDirectly() bool { return false }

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
	ctx := context.Background()
	wait := kv.owner.jetStreamWait()
	if retained := legacyPolicy(kv.KeyValue); retained != nil {
		var cancel context.CancelFunc
		ctx, cancel = retained.context(nil, retained.request)
		defer cancel()
		wait = noEnd
	}
	message, err := leaderGet(kv.owner, ctx, wait, stream, func(opt nats.JSOpt) (*nats.RawStreamMsg, error) {
		if revision == 0 {
			return kv.js.GetLastMsg(stream, subject, opt)
		}
		return kv.js.GetMsg(stream, revision, opt)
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
