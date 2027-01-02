package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
)

const (
	togetherWait       = time.Second
	togetherFirstPause = 10 * time.Millisecond
	togetherLastPause  = 160 * time.Millisecond
	togetherMostKeys   = 1000
)

// ErrCopyBehind is the error of ReadTogether where no copy of the bucket that answered holds what was asked of it.
var ErrCopyBehind = errors.New("the copies of the bucket that answered are behind")

// ReadTogether reads the newest record of each key at one moment and in one request. Any copy of the bucket may
// answer that holds it at least up to the revision notBelow, so the answer can be a moment old, but no older than
// that. A key that the answer lacks has no record.
//
// It asks a copy that is behind a few times more and then gives up (ErrCopyBehind), and after a second in any case, so
// its caller reads at the leader then. The login needs the bucket's subject for direct gets without a key. Where the hub
// refuses it, the error is ErrPublishDenied and comes at once. It does not ask kv's guard.
func (kv KeyValue) ReadTogether(ctx context.Context, keys []string, notBelow uint64) (map[string]LeaderEntry, error) {
	conn, bucket := kv.Conn(), kv.Bucket()
	if conn == nil || len(keys) > togetherMostKeys {
		return nil, fmt.Errorf("read %d keys of bucket %s together: %w", len(keys), bucket, errors.ErrUnsupported)
	}
	request, subjects := "$JS.API.DIRECT.GET.KV_"+bucket, make(map[string]string, len(keys))
	asked := make([]string, 0, len(keys))
	for _, key := range keys {
		if err := refusedKey(key, kv.leaderReadCheck(key)); err != nil {
			return nil, err
		}
		subject := "$KV." + bucket + "." + key
		subjects[subject] = key
		asked = append(asked, subject)
	}
	ctx, cancel := clock.WithShownTimeout(kv.owner.ownClock(), ctx, togetherWait)
	defer cancel()
	behind := func(upTo uint64) error {
		return fmt.Errorf("%w: bucket %s, up to %d and not to %d", ErrCopyBehind, bucket, upTo, notBelow)
	}
	var answered *uint64
	for pause := togetherFirstPause; ; pause *= 2 {
		type batch struct {
			messages []*nats.RawStreamMsg
			upTo     uint64
		}
		read, err := refusedByContext(kv.owner, ctx, func() []string { return []string{request} }, func(ctx context.Context) (batch, error) {
			messages, upTo, err := LastMessages(ctx, conn, request, asked)
			return batch{messages, upTo}, err
		})
		eventline.APIError("KeyValue.ReadTogether", "DIRECT.GET", err)
		switch {
		case ctx.Err() != nil && answered != nil:
			return nil, behind(*answered)
		case err != nil && !errors.Is(err, ErrNoneHeld):
			return nil, fmt.Errorf("read %d keys of bucket %s together: %w", len(keys), bucket, err)
		case err == nil && read.upTo >= notBelow:
			entries := make(map[string]LeaderEntry, len(read.messages))
			for _, message := range read.messages {
				key, is := subjects[message.Subject]
				if !is {
					return nil, fmt.Errorf("%w: read %d keys of bucket %s together, and one answer is for %q", ErrOtherAnswer, len(keys), bucket, message.Subject)
				}
				entries[key] = batchEntry(message)
			}
			return entries, nil
		}
		if pause > togetherLastPause || clock.Real().Sleep(ctx, pause) != nil {
			return nil, behind(read.upTo)
		}
		answered = &read.upTo
	}
}

func batchEntry(message *nats.RawStreamMsg) LeaderEntry {
	header := message.Header
	servers := len(header.Values("Status")) > 0 || len(header.Values("Nats-Stream-Source")) > 0 ||
		slices.ContainsFunc([]string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp}, func(name string) bool { return len(header.Values(name)) > 1 })
	entry := leaderEntryOf(kvOperation(header), header, servers, message.Sequence, message.Data)
	entry.Created = message.Time
	return entry
}
