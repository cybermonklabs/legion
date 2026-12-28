package bus_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const listedBucket = "envoy_test_listed_read"

func listedKeys(t *testing.T, url string) (natsgo.JetStreamContext, bus.KeyValue) {
	t.Helper()
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{Bucket: listedBucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	return js, kv
}

// TestAListedKeyTheLeaderCannotReadIsNoDeletedKey: a leader that cannot open the block of a message
// lists its key and finds no message there, the answer it also gives for a key that is gone.
func TestAListedKeyTheLeaderCannotReadIsNoDeletedKey(t *testing.T) {
	t.Parallel()
	const key = "asked"
	subject := testnats.KVSubject(listedBucket, key)
	kept := func(natsgo.KeyValue) error { return nil }
	deleted := func(kv natsgo.KeyValue) error { return kv.Delete(key) }
	purged := func(kv natsgo.KeyValue) error { return kv.Purge(key) }
	for _, row := range []struct {
		name   string
		then   func(natsgo.KeyValue) error
		missed int
		gone   int
		want   error
	}{
		{name: "a value", then: kept},
		{name: "a value read at the second try", then: kept, missed: 1},
		{name: "a value it cannot read", then: kept, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a deletion", then: deleted, want: natsgo.ErrKeyNotFound},
		{name: "a purge", then: purged, want: natsgo.ErrKeyNotFound},
		{name: "a deletion read at the second try", then: deleted, missed: 1, want: natsgo.ErrKeyNotFound},
		{name: "a deletion it cannot read", then: deleted, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a value gone before its first read", then: kept, gone: 1, want: natsgo.ErrKeyNotFound},
		{name: "a value gone before its second read", then: kept, missed: 1, gone: 2, want: natsgo.ErrKeyNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, held := listedKeys(t, url)
			unread := bustest.StartUnreadableKeys(t, url, listedBucket)
			_, kv := listedKeys(t, unread.URL())
			if _, err := held.Put(key, []byte("written")); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			if err := row.then(held.Legacy()); err != nil {
				t.Fatalf("remove %s: %v", key, err)
			}
			reads := 0
			unread.Before(func(read bustest.StoredRead) {
				if read.Subject != subject {
					return
				}
				if reads++; reads == row.gone {
					if err := js.PurgeStream("KV_"+listedBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
						t.Errorf("remove every message on %s: %v", subject, err)
					}
				}
			})
			unread.Fail(bustest.LastRead, subject, row.missed)
			entry, err := kv.GetListedFromLeader(testwait.Context(t), key)
			if row.want == nil {
				if err != nil || entry.Key() != key || string(entry.Value()) != "written" {
					t.Fatalf("GetListedFromLeader = %v (%v), want the value of %s", entry, err, key)
				}
				return
			}
			if !errors.Is(err, row.want) || entry != nil {
				t.Fatalf("GetListedFromLeader = %v (%v), want no entry and %v", entry, err, row.want)
			}
			var named *bus.UnreadableSubjectError
			if errors.As(err, &named) && (named.Stream != "KV_"+listedBucket || named.Subject != subject || errors.Is(err, natsgo.ErrKeyNotFound)) {
				t.Fatalf("the key the leader does not read is %+v (%v), want %s on KV_%s, and no key not found", named, err, subject, listedBucket)
			}
		})
	}
}

func entriesOf(entries []natsgo.KeyValueEntry) []string {
	var read []string
	for _, entry := range entries {
		read = append(read, fmt.Sprintf("%s=%s (%v)", entry.Key(), entry.Value(), entry.Operation()))
	}
	return read
}

type missingLeaderReads struct{ natsgo.KeyValue }

func (missingLeaderReads) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}

func TestAMissedKeyWhoseListingFailsIsAnError(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	closed := testnats.Connect(t, url)
	streams, err := jetstream.New(closed)
	if err != nil {
		t.Fatalf("open the streams of a connection: %v", err)
	}
	closed.Close()
	kv := bus.NewKeyValue(missingLeaderReads{held.Legacy()}, held.WatchHandle(), streams)
	if entry, err := kv.GetListedFromLeader(testwait.Context(t), "asked"); !errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, natsgo.ErrKeyNotFound) || entry != nil {
		t.Fatalf("GetListedFromLeader = %v (%v), want no entry and the listing's bus.ErrRequestLostWithConnection", entry, err)
	}
}

// TestTheNewestRevisionTheLeaderCannotReadIsNoEmptyBucket: a bucket that holds a message under the keys
// whose newest one is not read has a newest revision, unlike a bucket that holds none.
func TestTheNewestRevisionTheLeaderCannotReadIsNoEmptyBucket(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := listedKeys(t, url)
	unread := bustest.StartUnreadableKeys(t, url, listedBucket)
	_, kv := listedKeys(t, unread.URL())
	ctx := testwait.Context(t)
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); err != nil || newest != 0 {
		t.Fatalf("the newest revision of an empty bucket = %d (%v), want 0", newest, err)
	}
	written, err := held.Put("asked.a", []byte("written"))
	if err != nil {
		t.Fatalf("put asked.a: %v", err)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(listedBucket, "asked.*"), -1)
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); newest != 0 || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the newest revision the leader does not read = %d (%v), want bus.ErrUnreadableSubject", newest, err)
	}
	unread.Heal()
	if newest, err := kv.LastRevisionFromLeader(ctx, "asked.*"); err != nil || newest != written {
		t.Fatalf("the newest revision = %d (%v), want %d", newest, err, written)
	}
}

func TestTheFirstMessageFromARevisionIsTheLeaders(t *testing.T) {
	t.Parallel()
	_, kv := listedKeys(t, testnats.URL(t))
	ctx := testwait.Context(t)
	first, err := kv.Put("asked.a", []byte("written"))
	if err != nil {
		t.Fatalf("put asked.a: %v", err)
	}
	if _, err := kv.Put("other", []byte("written")); err != nil {
		t.Fatalf("put other: %v", err)
	}
	if err := kv.Delete("asked.b"); err != nil {
		t.Fatalf("delete asked.b: %v", err)
	}
	for _, row := range []struct {
		from     uint64
		key      string
		revision uint64
		op       natsgo.KeyValueOp
	}{
		{first, "asked.a", first, natsgo.KeyValuePut},
		{first + 1, "asked.b", first + 2, natsgo.KeyValueDelete},
	} {
		entry, err := kv.NextFromLeader(ctx, "asked.*", row.from)
		if err != nil {
			t.Fatalf("the first message from revision %d: %v", row.from, err)
		}
		if entry.Key() != row.key || entry.Revision() != row.revision || entry.Operation() != row.op || entry.Created().IsZero() {
			t.Fatalf("the first message from revision %d is %s at %d, %v, written %s, want %s at %d, %v", row.from, entry.Key(), entry.Revision(), entry.Operation(), entry.Created(), row.key, row.revision, row.op)
		}
	}
	if entry, err := kv.NextFromLeader(ctx, "asked.*", first+3); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the first message past the newest = %v (%v), want nats.ErrKeyNotFound", entry, err)
	}
}
