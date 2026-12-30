package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

// GetListedFromLeader reads a key from the stream's leader and answers nats.ErrKeyNotFound only where
// the key's newest message is a deletion or the leader lists the key no longer. A leader that cannot
// open the block that holds a message still lists its key and finds no message there, so a key that it
// lists again after a second read found none answers ErrUnreadableSubject, where GetFromLeader answers
// nats.ErrKeyNotFound.
//
// A server whose copy of the stream had a write error knows no leader and answers beside the leader. Where its
// answer comes first, the read is asked again for up to a second (ShareLeaderAsks), and then answers
// ErrNoLeaderAnswered.
func (kv KeyValue) GetListedFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	entry, err := kv.newestListed(ctx, key)
	if err != nil {
		return nil, err
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, nats.ErrKeyNotFound
	}
	return entry, nil
}

func (kv KeyValue) newestListed(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	return pastMiss(ctx, kv, key, func() (nats.KeyValueEntry, error) {
		entry, err := askLeader(ctx, kv, func(_ nats.KeyValueEntry, err error) bool { return !notTheLeaders(err) },
			func(ctx context.Context) (nats.KeyValueEntry, error) { return kv.NewestFromLeader(ctx, key) })
		if notTheLeaders(err) {
			err = fmt.Errorf("%w: %w", ErrNoLeaderAnswered, afterState(err))
		}
		return entry, err
	})
}

func pastMiss[T any](ctx context.Context, kv KeyValue, keys string, read func() (T, error)) (T, error) {
	var none T
	got, err := read()
	for reread := false; errors.Is(err, nats.ErrKeyNotFound); reread = true {
		unreadable := &UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: subjectsPrefix(kv.Bucket()) + keys}
		listed, listErr := kv.lists(ctx, keys)
		switch {
		case listErr != nil && reread:
			return none, fmt.Errorf("%w: %w", unreadable, afterState(listErr))
		case listErr != nil:
			return none, listErr
		case !listed:
			return none, err
		case reread:
			return none, unreadable
		}
		got, err = read()
	}
	return got, err
}

func (kv KeyValue) lists(ctx context.Context, keys string) (bool, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	page, err := kv.subjectsPageAt(ctx, keys, math.MaxInt32)
	if err == nil {
		err = current(page, 0)
	}
	if err != nil {
		return false, fmt.Errorf("list the keys %s of KV bucket %s from its stream: %w", keys, kv.Bucket(), err)
	}
	return page.Total > 0, nil
}

func (kv KeyValue) boundedRead(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return clock.WithShownTimeout(kv.owner.ownClock(), ctx, kv.owner.ownBucketReadTimeout())
}

// NextFromLeader reads the first message under keys at or after revision, a deletion included, from the
// stream's leader. It answers nats.ErrKeyNotFound where the bucket holds none from there on, and also
// where the leader cannot open the first block from there on that could hold one.
func (kv KeyValue) NextFromLeader(ctx context.Context, keys string, revision uint64) (nats.KeyValueEntry, error) {
	entry, err := kv.nextFromLeader(ctx, keys, revision)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return nil, fmt.Errorf("read the first message under %s of KV bucket %s from revision %d on from its stream's leader: %w", keys, kv.Bucket(), revision, err)
	}
	return entry, err
}

func (kv KeyValue) nextFromLeader(ctx context.Context, keys string, revision uint64) (nats.KeyValueEntry, error) {
	ctx, cancel := kv.boundedRead(ctx)
	defer cancel()
	prefix := subjectsPrefix(kv.Bucket())
	request, err := json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{revision, prefix + keys})
	if err != nil {
		return nil, err
	}
	answer, err := kv.requestStream(ctx, jsAPI("STREAM.MSG.GET", "KV_"+kv.Bucket()), request)
	if err != nil {
		return nil, err
	}
	var next struct {
		Error   *nats.APIError `json:"error"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs"`
			Data     []byte    `json:"data"`
			Time     time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &next); err != nil {
		return nil, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if next.Error != nil {
		eventline.APIError("KeyValue.nextFromLeader", "STREAM.MSG.GET", next.Error)
		if errors.Is(next.Error, nats.ErrMsgNotFound) {
			return nil, nats.ErrKeyNotFound
		}
		return nil, next.Error
	}
	if next.Message == nil {
		return nil, errors.New("the stream's answer holds no message")
	}
	key, ok := strings.CutPrefix(next.Message.Subject, prefix)
	if !ok || next.Message.Sequence < revision {
		return nil, fmt.Errorf("the stream answered subject %s at sequence %d", next.Message.Subject, next.Message.Sequence)
	}
	message := &nats.RawStreamMsg{Sequence: next.Message.Sequence, Data: next.Message.Data, Time: next.Message.Time}
	if len(next.Message.Header) > 0 {
		if message.Header, err = nats.DecodeHeadersMsg(next.Message.Header); err != nil {
			return nil, fmt.Errorf("decode the headers of sequence %d: %w", message.Sequence, err)
		}
	}
	return kv.entryOf(key, message), nil
}
