package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type inFlightDeletes struct {
	jetstream.KeyValue
	inFlight atomic.Int32
}

func (kv *inFlightDeletes) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	kv.inFlight.Add(1)
	defer kv.inFlight.Add(-1)
	return kv.KeyValue.Delete(ctx, key, opts...)
}

func TestAFencedDeleteWhoseCallerGaveUpChangesNothingLater(t *testing.T) {
	t.Parallel()
	counted, legacy, js, config := countedBucket(t, "envoy_no_stream_fenced_delete_test")
	fenced, err := counted.Put("key", []byte("kept"))
	if err != nil {
		t.Fatalf("put the key the delete is fenced on: %v", err)
	}
	watch := &inFlightDeletes{KeyValue: counted.WatchHandle()}
	kv := NewKeyValue(legacy, watch, counted.Streams())
	kv.noStreamWait = noStreamRowWait
	serve := keyUnserved(t, js, config)
	caller, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	before := legacy.conn.Stats().OutMsgs
	type bounded struct {
		answered bool
		err      error
	}
	deleted := make(chan error, 1)
	returned := make(chan bounded, 1)
	go func() {
		_, answered, err := BoundedOn(caller, kv, func() (struct{}, error) {
			err := kv.DeleteWithin(caller, "key", jetstream.LastRevision(fenced))
			deleted <- err
			return struct{}{}, err
		})
		returned <- bounded{answered: answered, err: err}
	}()
	awaitMessagesSent(t, legacy.conn, before, 5, "the delete's first send (nats.go's three requests), the bus's read of the stream and the bus's send again")
	giveUp()
	if got := testwait.Receive(t, "BoundedOn's return once its caller gave up", returned); got.answered && got.err == nil {
		t.Fatal("BoundedOn answered that the delete its caller gave up on, which the stream could not take, was made")
	}
	testwait.Until(t, "no send of the given-up delete in flight", func() (int32, bool) {
		n := watch.inFlight.Load()
		return n, n == 0
	})
	if err := serve(); err != nil {
		t.Fatalf("move the bucket's stream back onto its keys: %v", err)
	}
	answer := testwait.Receive(t, "the given-up delete's own answer", deleted)
	if entry, err := kv.Get("key"); err != nil || entry.Revision() != fenced {
		t.Fatalf("read the key once the given-up delete answered %v = %v, %v; want it still at revision %d: the given-up delete removed the key after its caller gave up", answer, entry, err, fenced)
	}
	if answer == nil {
		t.Fatal("the given-up delete answered that it deleted the key")
	}
}

type deleteContexts struct {
	jetstream.KeyValue
	mu   sync.Mutex
	sent []context.Context
}

func (kv *deleteContexts) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	kv.mu.Lock()
	kv.sent = append(kv.sent, ctx)
	kv.mu.Unlock()
	return kv.KeyValue.Delete(ctx, key, opts...)
}

func (kv *deleteContexts) contexts() []context.Context {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return slices.Clone(kv.sent)
}

type legacyDeletes struct {
	nats.KeyValue
	deletes atomic.Int32
}

func (kv *legacyDeletes) Delete(key string, opts ...nats.DeleteOpt) error {
	kv.deletes.Add(1)
	return kv.KeyValue.Delete(key, opts...)
}

type callerMark struct{}

// If this test fails because it is brittle, delete it.
func TestEveryDeleteOfDeleteAtAndDeleteAtReadGoesUnderItsCallersContext(t *testing.T) {
	t.Parallel()
	const bucket = "kv_delete_under_caller"
	_, kv := leaderReadBucket(t, bucket)
	conn := kv.Streams().Conn()
	source, err := kv.Put("ses_source", []byte("the source's record"))
	if err != nil {
		t.Fatalf("put ses_source: %v", err)
	}
	copied := testnats.ServerCopiesKey(t, conn, bucket, "ses_copy", bucket, "ses_source")
	reported, err := kv.Get("ses_copy")
	if err != nil || reported.Revision() != source {
		t.Fatalf("a direct get of ses_copy = revision %v (%v), want the source's %d: a delete fenced there would not be refused", reported, err, source)
	}
	_, unreadable := testnats.LegacyKeys(bucket, "u")
	if _, err := kv.Legacy().Put(unreadable, []byte("an earlier build's record")); err != nil {
		t.Fatalf("store the %d-byte key an earlier build could: %v", len(unreadable), err)
	}
	if _, err := kv.ReadFromLeader(t.Context(), unreadable); !errors.Is(err, ErrRefused) {
		t.Fatalf("a leader read of the %d-byte key = %v, want ErrRefused: DeleteAtRead would not delete it after a refused read", len(unreadable), err)
	}

	for _, tc := range []struct {
		name    string
		deletes int
		call    func(ctx context.Context, kv KeyValue) error
	}{
		{
			name:    "DeleteAt's first delete and its delete after a record the server wrote refused it",
			deletes: 2,
			call: func(ctx context.Context, kv KeyValue) error {
				revision, err := kv.DeleteAt(ctx, "ses_copy", reported.Revision())
				if err == nil && revision != copied {
					return fmt.Errorf("DeleteAt(ses_copy) at the direct get's revision %d deleted at %d, want the copy's %d", reported.Revision(), revision, copied)
				}
				return err
			},
		},
		{
			name:    "DeleteAtRead's delete after a refused read",
			deletes: 1,
			call: func(ctx context.Context, kv KeyValue) error {
				deleted, err := kv.DeleteAtRead(ctx, unreadable)
				if err == nil && (deleted.Kind != (LeaderEntry{}).Kind || deleted.Revision != 0 || deleted.Value != nil) {
					return fmt.Errorf("DeleteAtRead of the %d-byte key answered %+v, want the zero LeaderEntry", len(unreadable), deleted)
				}
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := &legacyDeletes{KeyValue: kv.Legacy()}
			recording := &deleteContexts{KeyValue: kv.WatchHandle()}
			handle := NewKeyValue(legacy, recording, kv.Streams())
			rowEnd := rowWait(t)
			deadline, _ := rowEnd.Deadline()
			handle.noStreamWait = time.Until(deadline) + time.Hour
			caller := context.WithValue(rowEnd, callerMark{}, tc.name)
			if err := tc.call(caller, handle); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if n := legacy.deletes.Load(); n != 0 {
				t.Fatalf("%s: %d deletes went through the legacy handle, which takes no context, so they go on after their caller gave up", tc.name, n)
			}
			sent := recording.contexts()
			if len(sent) != tc.deletes {
				t.Fatalf("%s: the jetstream handle saw %d deletes, want %d", tc.name, len(sent), tc.deletes)
			}
			want := deadline.Add(-NoStreamMargin)
			for i, ctx := range sent {
				got, ok := ctx.Deadline()
				if ctx.Value(callerMark{}) != tc.name || !ok || !got.Equal(want) {
					t.Fatalf("%s: delete %d of %d was sent under a context carrying %v with deadline %v (%v), want the caller's value and the caller's deadline less NoStreamMargin, %v: a context that does not end with its caller's",
						tc.name, i+1, len(sent), ctx.Value(callerMark{}), got, ok, want)
				}
			}
		})
	}
	if _, err := kv.Get("ses_copy"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Get(ses_copy) after DeleteAt = %v, want %v", err, nats.ErrKeyNotFound)
	}
}
