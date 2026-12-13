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

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// inFlightDeletes is a bucket's jetstream handle that counts the deletes in flight through it: a
// delete is in flight from the moment the handle is handed it until nats.go has answered it, its
// own sends again included.
type inFlightDeletes struct {
	jetstream.KeyValue
	inFlight atomic.Int32
}

func (kv *inFlightDeletes) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	kv.inFlight.Add(1)
	defer kv.inFlight.Add(-1)
	return kv.KeyValue.Delete(ctx, key, opts...)
}

// A fenced delete its caller gave up on (DeleteWithin inside BoundedOn) changes nothing after the
// caller has: here the bucket's stream does not take the key, so the delete draws "no response from
// stream" and the bus's loop sends it again; the caller gives up and BoundedOn returns; once no
// send of the delete is in flight the stream takes the key again, the caller writes nothing more,
// and once the given-up delete itself has answered the key still holds the revision the delete was
// fenced on. A delete through the legacy handle, which takes no context, goes on sending for the
// handle's whole noStreamWait after its caller gave up, and lands once the stream takes the key.
//
// The wait for no send in flight is what keeps the order of the sends off the clock: nats.go reads
// a send's context just before the send, so a send that read it just before the caller gave up can
// still go out a moment after, and the stream must not take the key again until such a send has
// been answered. Every send after that reads a context that has ended, and sends nothing.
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

// deleteContexts is a bucket's jetstream handle that records the context each delete through it
// was sent with.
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

// legacyDeletes is a bucket's legacy handle that counts the deletes sent through it, none of which
// takes a context.
type legacyDeletes struct {
	nats.KeyValue
	deletes atomic.Int32
}

func (kv *legacyDeletes) Delete(key string, opts ...nats.DeleteOpt) error {
	kv.deletes.Add(1)
	return kv.KeyValue.Delete(key, opts...)
}

// callerMark is the key of the value a row's caller context carries, which every context derived
// from it carries too.
type callerMark struct{}

// deleteCallerDeadline keeps the caller deadline's arithmetic representable under -timeout 0.
// It arms no timer: the embedded shared wait still owns the caller's lifetime.
type deleteCallerDeadline struct {
	context.Context
	at time.Time
}

func (d deleteCallerDeadline) Deadline() (time.Time, bool) { return d.at, true }

// Every delete DeleteAt and DeleteAtRead send goes through the jetstream handle under a context
// that ends with their caller's: DeleteAt's first delete and its delete after a record the server
// wrote refused the first as a conflict (testnats.ServerCopiesKey, as
// TestADeleteAtReadDeletesACopyAtItsTrueSequence makes it), and DeleteAtRead's delete after a
// read it may not make (ErrRefused: a key an earlier build stored past the read bound,
// testnats.LegacyKeys). Each context the handle records carries the caller's value and the
// caller's deadline less noStreamMargin (writtenWithin), which only a context derived from the
// caller's holds: the handle's noStreamWait reaches past the caller's deadline, so a context
// derived from none would end later. None goes through the legacy handle, which takes no context.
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
			rowEnd := testwait.Context(t)
			deadline, bounded := rowEnd.Deadline()
			if !bounded {
				deadline = time.Now().Add(time.Hour)
				rowEnd = deleteCallerDeadline{Context: rowEnd, at: deadline}
			}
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
			want := deadline.Add(-noStreamMargin)
			for i, ctx := range sent {
				got, ok := ctx.Deadline()
				if ctx.Value(callerMark{}) != tc.name || !ok || !got.Equal(want) {
					t.Fatalf("%s: delete %d of %d was sent under a context carrying %v with deadline %v (%v), want the caller's value and the caller's deadline less noStreamMargin, %v: a context that does not end with its caller's",
						tc.name, i+1, len(sent), ctx.Value(callerMark{}), got, ok, want)
				}
			}
		})
	}
	if _, err := kv.Get("ses_copy"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Get(ses_copy) after DeleteAt = %v, want %v", err, nats.ErrKeyNotFound)
	}
}
